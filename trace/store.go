package trace

import (
	"sort"
	"strings"
	"sync"
	"time"
)

// MemoryStore keeps the most recent traces in memory and implements Recorder.
// It is the default backing store for the console's trace views.
type MemoryStore struct {
	mu        sync.RWMutex
	maxTraces int
	traces    map[string]*storedTrace
	order     []string // trace ids, oldest first
	subs      map[chan SpanData]struct{}
}

type storedTrace struct {
	spans   map[string]SpanData
	updated time.Time
}

// NewMemoryStore keeps up to maxTraces traces (default 2000), evicting the oldest.
func NewMemoryStore(maxTraces int) *MemoryStore {
	if maxTraces <= 0 {
		maxTraces = 2000
	}
	return &MemoryStore{maxTraces: maxTraces, traces: map[string]*storedTrace{}, subs: map[chan SpanData]struct{}{}}
}

// OnStart implements Recorder.
func (m *MemoryStore) OnStart(s SpanData) { m.put(s) }

// OnEnd implements Recorder.
func (m *MemoryStore) OnEnd(s SpanData) { m.put(s) }

func (m *MemoryStore) put(s SpanData) {
	m.mu.Lock()
	t, ok := m.traces[s.TraceID]
	if !ok {
		t = &storedTrace{spans: map[string]SpanData{}}
		m.traces[s.TraceID] = t
		m.order = append(m.order, s.TraceID)
		for len(m.order) > m.maxTraces {
			delete(m.traces, m.order[0])
			m.order = m.order[1:]
		}
	}
	t.spans[s.SpanID] = s
	t.updated = time.Now()
	for c := range m.subs {
		select {
		case c <- s:
		default: // slow subscriber: drop rather than block instrumented code
		}
	}
	m.mu.Unlock()
}

// Subscribe streams every span update until cancel is called.
func (m *MemoryStore) Subscribe(buffer int) (<-chan SpanData, func()) {
	if buffer <= 0 {
		buffer = 256
	}
	c := make(chan SpanData, buffer)
	m.mu.Lock()
	m.subs[c] = struct{}{}
	m.mu.Unlock()
	var once sync.Once
	return c, func() {
		once.Do(func() {
			m.mu.Lock()
			delete(m.subs, c)
			close(c)
			m.mu.Unlock()
		})
	}
}

// Trace returns every span of one trace, ordered by start time.
func (m *MemoryStore) Trace(traceID string) ([]SpanData, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	t, ok := m.traces[traceID]
	if !ok {
		return nil, false
	}
	out := make([]SpanData, 0, len(t.spans))
	for _, s := range t.spans {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out, true
}

// Span returns one span by trace and span id.
func (m *MemoryStore) Span(traceID, spanID string) (SpanData, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if t, ok := m.traces[traceID]; ok {
		s, ok := t.spans[spanID]
		return s, ok
	}
	return SpanData{}, false
}

// Query filters trace summaries.
type Query struct {
	Kind   Kind      // root span kind
	Status Status    // root status; "error" also matches traces with any failed span
	Text   string    // substring of any span name or attribute value
	Since  time.Time // root started at or after
	Until  time.Time // root started before (zero: no bound)
	Attr   map[string]string
	// MinDuration and MaxDuration bound the trace duration (zero: no bound).
	MinDuration time.Duration
	MaxDuration time.Duration
	// Before is a pagination cursor: only traces recorded before the trace
	// with this id are returned (Page.Next of the previous page).
	Before string
	Limit  int // default 100
}

// Page is one page of Search results. Next is the cursor of the following
// (older) page, or "" when there are no more matches.
type Page struct {
	Traces []Summary `json:"traces"`
	Next   string    `json:"next,omitempty"`
}

// Summary describes one trace by its root span.
type Summary struct {
	TraceID    string   `json:"trace_id"`
	Root       SpanData `json:"root"`
	Spans      int      `json:"spans"`
	Errors     int      `json:"errors"`
	Running    int      `json:"running"`
	DurationMs float64  `json:"duration_ms"`
	Kinds      []Kind   `json:"kinds"`
}

// Search returns matching trace summaries, newest first.
func (m *MemoryStore) Search(q Query) []Summary { return m.SearchPage(q).Traces }

// SearchPage returns one page of matching trace summaries, newest first,
// with the cursor of the next page.
func (m *MemoryStore) SearchPage(q Query) Page {
	if q.Limit <= 0 {
		q.Limit = 100
	}
	text := strings.ToLower(q.Text)
	m.mu.RLock()
	defer m.mu.RUnlock()
	start := len(m.order) - 1
	if q.Before != "" {
		start = -1
		for i := len(m.order) - 1; i >= 0; i-- {
			if m.order[i] == q.Before {
				start = i - 1
				break
			}
		}
	}
	page := Page{Traces: []Summary{}}
	for i := start; i >= 0; i-- {
		t := m.traces[m.order[i]]
		sum, ok := summarize(m.order[i], t)
		if !ok || !q.matches(sum, t, text) {
			continue
		}
		if len(page.Traces) == q.Limit {
			page.Next = page.Traces[len(page.Traces)-1].TraceID
			break
		}
		page.Traces = append(page.Traces, sum)
	}
	return page
}

func (q Query) matches(sum Summary, t *storedTrace, text string) bool {
	switch {
	case q.Kind != "" && sum.Root.Kind != q.Kind:
		return false
	case q.Status != "" && sum.Root.Status != q.Status && !(q.Status == StatusError && sum.Errors > 0):
		return false
	case !q.Since.IsZero() && sum.Root.Start.Before(q.Since):
		return false
	case !q.Until.IsZero() && !sum.Root.Start.Before(q.Until):
		return false
	case q.MinDuration > 0 && sum.DurationMs < float64(q.MinDuration.Microseconds())/1000:
		return false
	case q.MaxDuration > 0 && sum.DurationMs >= float64(q.MaxDuration.Microseconds())/1000:
		return false
	case len(q.Attr) > 0 && !attrsMatch(t, q.Attr):
		return false
	case text != "" && !strings.Contains(sum.TraceID, text) && !textMatch(t, text):
		return false
	}
	return true
}

// SpanQuery filters individual spans across traces (SearchSpans).
type SpanQuery struct {
	Kind   Kind
	Status Status
	Text   string // substring of the span name, error or an attribute value
	Since  time.Time
	Attr   map[string]string // every key must match on the span itself
	Limit  int               // default 100
}

// SearchSpans returns matching spans across every stored trace, newest
// start first. It answers "the last 50 model calls" or "every run of agent
// x" without knowing their traces.
func (m *MemoryStore) SearchSpans(q SpanQuery) []SpanData {
	if q.Limit <= 0 {
		q.Limit = 100
	}
	text := strings.ToLower(q.Text)
	m.mu.RLock()
	out := []SpanData{}
	for i := len(m.order) - 1; i >= 0; i-- {
		t := m.traces[m.order[i]]
		if !q.Since.IsZero() && t.updated.Before(q.Since) {
			continue
		}
		for _, s := range t.spans {
			if q.Kind != "" && s.Kind != q.Kind {
				continue
			}
			if q.Status != "" && s.Status != q.Status {
				continue
			}
			if !q.Since.IsZero() && s.Start.Before(q.Since) {
				continue
			}
			if !spanAttrsMatch(s, q.Attr) || (text != "" && !spanTextMatch(s, text)) {
				continue
			}
			out = append(out, s)
		}
	}
	m.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Start.After(out[j].Start) })
	if len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out
}

func spanAttrsMatch(s SpanData, want map[string]string) bool {
	for k, v := range want {
		av, ok := s.Attrs[k]
		if !ok || !strings.EqualFold(stringOf(av), v) {
			return false
		}
	}
	return true
}

func spanTextMatch(s SpanData, text string) bool {
	if strings.Contains(strings.ToLower(s.Name), text) || strings.Contains(strings.ToLower(s.Error), text) {
		return true
	}
	for _, v := range s.Attrs {
		if strings.Contains(strings.ToLower(stringOf(v)), text) {
			return true
		}
	}
	return false
}

func summarize(id string, t *storedTrace) (Summary, bool) {
	sum := Summary{TraceID: id, Spans: len(t.spans)}
	kinds := map[Kind]bool{}
	var root *SpanData
	var end time.Time
	for _, s := range t.spans {
		s := s
		kinds[s.Kind] = true
		if s.Status == StatusError {
			sum.Errors++
		}
		if s.Status == StatusRunning {
			sum.Running++
		}
		if s.End.After(end) {
			end = s.End
		}
		if root == nil || isRootBetter(s, *root, t) {
			root = &s
		}
	}
	if root == nil {
		return sum, false
	}
	sum.Root = *root
	if sum.Running == 0 && !end.IsZero() {
		sum.DurationMs = float64(end.Sub(root.Start).Microseconds()) / 1000
	} else {
		sum.DurationMs = float64(time.Since(root.Start).Microseconds()) / 1000
	}
	for k := range kinds {
		sum.Kinds = append(sum.Kinds, k)
	}
	sort.Slice(sum.Kinds, func(i, j int) bool { return sum.Kinds[i] < sum.Kinds[j] })
	return sum, true
}

// isRootBetter prefers spans whose parent is not in this trace (true roots),
// then the earliest.
func isRootBetter(a, b SpanData, t *storedTrace) bool {
	_, aHasParent := t.spans[a.ParentID]
	_, bHasParent := t.spans[b.ParentID]
	aRoot, bRoot := a.ParentID == "" || !aHasParent, b.ParentID == "" || !bHasParent
	if aRoot != bRoot {
		return aRoot
	}
	return a.Start.Before(b.Start)
}

func attrsMatch(t *storedTrace, want map[string]string) bool {
	for k, v := range want {
		found := false
		for _, s := range t.spans {
			if av, ok := s.Attrs[k]; ok && strings.EqualFold(stringOf(av), v) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func textMatch(t *storedTrace, text string) bool {
	for _, s := range t.spans {
		if spanTextMatch(s, text) {
			return true
		}
	}
	return false
}

func stringOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return strings.Trim(preview(v), `"`)
}

// Multi fans spans out to several recorders.
type Multi []Recorder

func (m Multi) OnStart(s SpanData) {
	for _, r := range m {
		r.OnStart(s)
	}
}

func (m Multi) OnEnd(s SpanData) {
	for _, r := range m {
		r.OnEnd(s)
	}
}
