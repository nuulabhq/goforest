// Package trace records what Forest does as a tree of spans, so every run can
// be followed end to end: a queue job → the workflow it starts → each step →
// the agent run inside a step → its tool calls → each LLM gateway attempt.
//
// Spans travel through context.Context. Instrumented packages call Start and
// End; nothing is recorded until a Recorder is installed with SetRecorder (or
// passed via WithRecorder), so the overhead without tracing is a context
// lookup. The model maps cleanly onto OpenTelemetry (trace and span ids are
// 16- and 8-byte hex, kinds and statuses are strings, attributes are flat).
package trace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// Kind classifies a span for filtering and display.
type Kind string

const (
	KindWorkflow Kind = "workflow" // a workflow run
	KindStep     Kind = "step"     // one workflow step
	KindJob      Kind = "job"      // one queue job execution
	KindAgent    Kind = "agent"    // an agent run
	KindLLM      Kind = "llm"      // one model call (one gateway attempt)
	KindTool     Kind = "tool"     // one tool call
	KindHTTP     Kind = "http"     // an inbound API request
	KindMission  Kind = "mission"  // a factory mission
	KindStage    Kind = "stage"    // a mission stage (plan, implement, qa, ...)
	KindInternal Kind = "internal"
)

// Status is a span's outcome.
type Status string

const (
	StatusRunning   Status = "running"
	StatusOK        Status = "ok"
	StatusError     Status = "error"
	StatusCancelled Status = "cancelled"
)

// Event is a timestamped point inside a span (a retry, a log line, a signal).
type Event struct {
	Time  time.Time      `json:"time"`
	Name  string         `json:"name"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

// Span is one unit of work. Spans are safe for concurrent use.
type Span struct {
	TraceID  string         `json:"trace_id"`
	SpanID   string         `json:"span_id"`
	ParentID string         `json:"parent_id,omitempty"`
	Name     string         `json:"name"`
	Kind     Kind           `json:"kind"`
	Status   Status         `json:"status"`
	Start    time.Time      `json:"start"`
	EndTime  time.Time      `json:"end,omitzero"`
	Attrs    map[string]any `json:"attrs,omitempty"`
	Events   []Event        `json:"events,omitempty"`
	Error    string         `json:"error,omitempty"`
	// Input and Output are previews (truncated to MaxPreviewBytes) of what went in and came out.
	Input  string `json:"input,omitempty"`
	Output string `json:"output,omitempty"`

	mu       sync.Mutex
	recorder Recorder
	ended    atomic.Bool
}

// MaxPreviewBytes bounds Input/Output previews and string attributes.
var MaxPreviewBytes = 4096

// Recorder receives spans. OnStart is called when a span begins (so live UIs
// can show running work) and OnEnd when it finishes. Implementations must be
// fast and safe for concurrent use; they receive a snapshot, never the live span.
type Recorder interface {
	OnStart(s SpanData)
	OnEnd(s SpanData)
}

// SpanData is an immutable copy of a span.
type SpanData struct {
	TraceID    string         `json:"trace_id"`
	SpanID     string         `json:"span_id"`
	ParentID   string         `json:"parent_id,omitempty"`
	Name       string         `json:"name"`
	Kind       Kind           `json:"kind"`
	Status     Status         `json:"status"`
	Start      time.Time      `json:"start"`
	End        time.Time      `json:"end,omitzero"`
	DurationMs float64        `json:"duration_ms,omitempty"`
	Attrs      map[string]any `json:"attrs,omitempty"`
	Events     []Event        `json:"events,omitempty"`
	Error      string         `json:"error,omitempty"`
	Input      string         `json:"input,omitempty"`
	Output     string         `json:"output,omitempty"`
}

/* ───────────────────────── global recorder ───────────────────────── */

var global atomic.Pointer[recorderBox]

type recorderBox struct{ r Recorder }

// SetRecorder installs the process-wide recorder. Pass nil to disable tracing.
func SetRecorder(r Recorder) {
	if r == nil {
		global.Store(nil)
		return
	}
	global.Store(&recorderBox{r})
}

// GlobalRecorder returns the installed recorder, or nil.
func GlobalRecorder() Recorder {
	if b := global.Load(); b != nil {
		return b.r
	}
	return nil
}

type ctxKey struct{}
type recorderKey struct{}

// WithRecorder overrides the recorder for spans started from ctx (tests, multi-tenant setups).
func WithRecorder(ctx context.Context, r Recorder) context.Context {
	return context.WithValue(ctx, recorderKey{}, r)
}

// WithAdditionalRecorder sends spans started from the returned context to r
// and the recorder currently in effect for ctx (local or global). A nil r
// leaves ctx unchanged. Existing spans keep their original recorder.
func WithAdditionalRecorder(ctx context.Context, r Recorder) context.Context {
	if r == nil {
		return ctx
	}
	if current := recorderFor(ctx); current != nil {
		r = Multi{current, r}
	}
	return WithRecorder(ctx, r)
}

func recorderFor(ctx context.Context) Recorder {
	if r, ok := ctx.Value(recorderKey{}).(Recorder); ok {
		return r
	}
	return GlobalRecorder()
}

// Enabled reports whether spans started from ctx are recorded. Instrumented
// code uses it to skip building attributes when tracing is off.
func Enabled(ctx context.Context) bool { return recorderFor(ctx) != nil }

// FromContext returns the current span, or nil.
func FromContext(ctx context.Context) *Span {
	s, _ := ctx.Value(ctxKey{}).(*Span)
	return s
}

// ContextWithSpan returns ctx carrying s as the current span.
func ContextWithSpan(ctx context.Context, s *Span) context.Context {
	if s == nil {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{}, s)
}

/* ───────────────────────── starting and ending spans ───────────────────────── */

// Option configures a span at start.
type Option func(*Span)

// WithAttrs sets initial attributes. Attributes whose key names a secret
// (IsSecretKey) are recorded as Redacted.
func WithAttrs(attrs map[string]any) Option {
	return func(s *Span) {
		for k, v := range attrs {
			s.Attrs[k] = attrValue(k, v)
		}
	}
}

// WithInput records an input preview (JSON-encoded if not a string).
func WithInput(v any) Option { return func(s *Span) { s.Input = preview(v) } }

// WithParent links the span to an explicit remote parent (e.g. a trace id
// stored on a queue job), when ctx has no current span.
func WithParent(traceID, parentSpanID string) Option {
	return func(s *Span) {
		if s.ParentID == "" && traceID != "" {
			s.TraceID, s.ParentID = traceID, parentSpanID
		}
	}
}

// WithTraceID starts a root span in a chosen trace (e.g. the run id of a workflow).
func WithTraceID(traceID string) Option {
	return func(s *Span) {
		if s.ParentID == "" && traceID != "" {
			s.TraceID = traceID
		}
	}
}

// Start begins a span as a child of the span in ctx (or a new root). It returns
// a context carrying the new span. When no recorder is installed it returns
// ctx unchanged and a nil span; all Span methods are nil-safe, so callers
// never need to check.
func Start(ctx context.Context, kind Kind, name string, opts ...Option) (context.Context, *Span) {
	rec := recorderFor(ctx)
	if rec == nil {
		return ctx, nil
	}
	s := &Span{
		SpanID:   newID(8),
		Name:     name,
		Kind:     kind,
		Status:   StatusRunning,
		Start:    time.Now(),
		Attrs:    map[string]any{},
		recorder: rec,
	}
	if parent := FromContext(ctx); parent != nil {
		s.TraceID, s.ParentID = parent.TraceID, parent.SpanID
	}
	for _, opt := range opts {
		opt(s)
	}
	if s.TraceID == "" {
		s.TraceID = newID(16)
	}
	rec.OnStart(s.Snapshot())
	return ContextWithSpan(ctx, s), s
}

// SetAttr sets one attribute.
func (s *Span) SetAttr(key string, v any) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.Attrs[key] = attrValue(key, v)
	s.mu.Unlock()
}

// SetAttrs merges attributes.
func (s *Span) SetAttrs(attrs map[string]any) {
	if s == nil {
		return
	}
	s.mu.Lock()
	for k, v := range attrs {
		s.Attrs[k] = attrValue(k, v)
	}
	s.mu.Unlock()
}

// AddEvent records a point-in-time event (retry, signal, log line).
func (s *Span) AddEvent(name string, attrs map[string]any) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if len(s.Events) < 256 {
		clamped := make(map[string]any, len(attrs))
		for k, v := range attrs {
			clamped[k] = attrValue(k, v)
		}
		s.Events = append(s.Events, Event{Time: time.Now(), Name: name, Attrs: clamped})
	}
	s.mu.Unlock()
}

// SetInput / SetOutput record previews.
func (s *Span) SetInput(v any) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.Input = preview(v)
	s.mu.Unlock()
}

func (s *Span) SetOutput(v any) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.Output = preview(v)
	s.mu.Unlock()
}

// End finishes the span with err's outcome (nil = ok, context.Canceled = cancelled).
// Calling End more than once has no effect.
func (s *Span) End(err error) {
	if s == nil || !s.ended.CompareAndSwap(false, true) {
		return
	}
	s.mu.Lock()
	s.EndTime = time.Now()
	switch {
	case err == nil:
		s.Status = StatusOK
	case isCancel(err):
		s.Status = StatusCancelled
		s.Error = err.Error()
	default:
		s.Status = StatusError
		s.Error = truncate(err.Error())
	}
	s.mu.Unlock()
	s.recorder.OnEnd(s.Snapshot())
}

// EndStatus finishes the span with an explicit status (e.g. a QA gate that
// "fails" without a Go error).
func (s *Span) EndStatus(status Status, message string) {
	if s == nil || !s.ended.CompareAndSwap(false, true) {
		return
	}
	s.mu.Lock()
	s.EndTime = time.Now()
	s.Status = status
	if message != "" {
		s.Error = truncate(message)
	}
	s.mu.Unlock()
	s.recorder.OnEnd(s.Snapshot())
}

// IDs returns the trace and span id ("" for a nil span), for storing on jobs or records.
func (s *Span) IDs() (traceID, spanID string) {
	if s == nil {
		return "", ""
	}
	return s.TraceID, s.SpanID
}

// Snapshot copies the span's current state.
func (s *Span) Snapshot() SpanData {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := SpanData{
		TraceID: s.TraceID, SpanID: s.SpanID, ParentID: s.ParentID,
		Name: s.Name, Kind: s.Kind, Status: s.Status,
		Start: s.Start, End: s.EndTime, Error: s.Error, Input: s.Input, Output: s.Output,
		Attrs:  make(map[string]any, len(s.Attrs)),
		Events: append([]Event(nil), s.Events...),
	}
	for k, v := range s.Attrs {
		d.Attrs[k] = v
	}
	if !s.EndTime.IsZero() {
		d.DurationMs = float64(s.EndTime.Sub(s.Start).Microseconds()) / 1000
	}
	return d
}

/* ───────────────────────── helpers ───────────────────────── */

func newID(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func isCancel(err error) bool {
	return err == context.Canceled || (err != nil && err.Error() == context.Canceled.Error())
}

func truncate(s string) string {
	if len(s) > MaxPreviewBytes {
		return s[:MaxPreviewBytes] + fmt.Sprintf("…[%d more bytes]", len(s)-MaxPreviewBytes)
	}
	return s
}

// preview renders an input or output preview. Secret keys in maps and in
// JSON text are redacted (see IsSecretKey) before it is truncated.
func preview(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return truncate(redactJSON(t))
	case []byte:
		return truncate(redactJSON(string(t)))
	case json.RawMessage:
		return truncate(redactJSON(string(t)))
	case error:
		return truncate(t.Error())
	}
	b, err := json.Marshal(v)
	if err != nil {
		return truncate(fmt.Sprint(v))
	}
	return truncate(redactJSON(string(b)))
}

func clampAttr(v any) any {
	switch t := v.(type) {
	case string:
		return truncate(t)
	case error:
		return truncate(t.Error())
	case time.Duration:
		return t.String()
	case fmt.Stringer:
		return truncate(t.String())
	}
	return v
}
