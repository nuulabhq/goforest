package trace

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// seedMany records n one-span traces named t0..t(n-1), oldest first.
func seedMany(t *testing.T, n int) *MemoryStore {
	t.Helper()
	store := NewMemoryStore(100)
	for i := range n {
		ctx := WithRecorder(context.Background(), store)
		_, s := Start(ctx, KindJob, "t"+string(rune('0'+i)), WithAttrs(map[string]any{AttrJobID: "j"}))
		s.End(nil)
	}
	return store
}

func TestSearchPagePagination(t *testing.T) {
	store := seedMany(t, 5)
	p1 := store.SearchPage(Query{Limit: 2})
	if len(p1.Traces) != 2 || p1.Traces[0].Root.Name != "t4" || p1.Traces[1].Root.Name != "t3" || p1.Next == "" {
		t.Fatalf("page 1 = %+v", p1)
	}
	p2 := store.SearchPage(Query{Limit: 2, Before: p1.Next})
	if len(p2.Traces) != 2 || p2.Traces[0].Root.Name != "t2" || p2.Next == "" {
		t.Fatalf("page 2 = %+v", p2)
	}
	p3 := store.SearchPage(Query{Limit: 2, Before: p2.Next})
	if len(p3.Traces) != 1 || p3.Traces[0].Root.Name != "t0" || p3.Next != "" {
		t.Fatalf("page 3 = %+v", p3)
	}
	// An exact fit has no next page.
	if p := store.SearchPage(Query{Limit: 5}); p.Next != "" || len(p.Traces) != 5 {
		t.Fatalf("exact page = %d traces, next %q", len(p.Traces), p.Next)
	}
	// An unknown cursor (an evicted trace) returns nothing rather than page 1 again.
	if p := store.SearchPage(Query{Before: "gone"}); len(p.Traces) != 0 {
		t.Fatalf("unknown cursor = %d traces", len(p.Traces))
	}
}

func TestSearchTimeAndDurationBounds(t *testing.T) {
	store := NewMemoryStore(10)
	now := time.Now()
	put := func(id string, start time.Time, d time.Duration) {
		store.OnEnd(SpanData{TraceID: id, SpanID: id + "s", Name: id, Kind: KindJob, Status: StatusOK, Start: start, End: start.Add(d)})
	}
	put("old", now.Add(-2*time.Hour), 10*time.Millisecond)
	put("slow", now.Add(-time.Minute), 2*time.Second)
	put("fast", now.Add(-time.Minute), 5*time.Millisecond)

	names := func(q Query) string {
		var out []string
		for _, s := range store.Search(q) {
			out = append(out, s.TraceID)
		}
		return strings.Join(out, ",")
	}
	if got := names(Query{Until: now.Add(-time.Hour)}); got != "old" {
		t.Fatalf("until = %q", got)
	}
	if got := names(Query{MinDuration: time.Second}); got != "slow" {
		t.Fatalf("min_duration = %q", got)
	}
	if got := names(Query{MaxDuration: 100 * time.Millisecond, Since: now.Add(-time.Hour)}); got != "fast" {
		t.Fatalf("max_duration+since = %q", got)
	}
	if got := names(Query{Text: "slo"}); got != "slow" {
		t.Fatalf("text by name = %q", got)
	}
	if got := names(Query{Text: "fas"}); got != "fast" {
		t.Fatalf("text by trace id = %q", got)
	}
}

func TestSearchSpansAcrossTraces(t *testing.T) {
	store := NewMemoryStore(10)
	for i, model := range []string{"gpt-4o", "claude", "gpt-4o"} {
		ctx := WithRecorder(context.Background(), store)
		ctx, agent := Start(ctx, KindAgent, "agent", WithAttrs(map[string]any{AttrAgentID: "a1"}))
		_, llm := Start(ctx, KindLLM, "openai/"+model, WithAttrs(map[string]any{AttrModel: model, AttrAttempt: i + 1}))
		if i == 1 {
			llm.End(errors.New("rate limited"))
		} else {
			llm.End(nil)
		}
		agent.End(nil)
		time.Sleep(time.Millisecond)
	}
	all := store.SearchSpans(SpanQuery{Kind: KindLLM})
	if len(all) != 3 || all[0].Attrs[AttrAttempt] != 3 {
		t.Fatalf("llm spans newest first = %+v", all)
	}
	if got := store.SearchSpans(SpanQuery{Kind: KindLLM, Attr: map[string]string{AttrModel: "gpt-4o"}}); len(got) != 2 {
		t.Fatalf("attr filter = %d", len(got))
	}
	if got := store.SearchSpans(SpanQuery{Status: StatusError}); len(got) != 1 || got[0].Error != "rate limited" {
		t.Fatalf("status filter = %+v", got)
	}
	if got := store.SearchSpans(SpanQuery{Text: "rate"}); len(got) != 1 {
		t.Fatalf("text filter = %d", len(got))
	}
	if got := store.SearchSpans(SpanQuery{Kind: KindAgent, Limit: 2}); len(got) != 2 {
		t.Fatalf("limit = %d", len(got))
	}
}

func TestHandlerPagingSpansAndOTLP(t *testing.T) {
	store := seedMany(t, 3)
	h := Handler(store)

	var page Page
	getJSON(t, h, "/api/traces?limit=2", 200, &page)
	if len(page.Traces) != 2 || page.Next == "" {
		t.Fatalf("page = %+v", page)
	}
	var page2 Page
	getJSON(t, h, "/api/traces?limit=2&before="+page.Next, 200, &page2)
	if len(page2.Traces) != 1 || page2.Next != "" {
		t.Fatalf("second page = %+v", page2)
	}
	getJSON(t, h, "/api/traces?min_duration=-1s", 400, nil)
	getJSON(t, h, "/api/traces?until=yesterday", 400, nil)
	getJSON(t, h, "/api/traces?until=1m&min_duration=0s&max_duration=1h", 200, &page)

	var spans struct{ Spans []SpanData }
	getJSON(t, h, "/api/traces/spans?kind=job&attr=job_id:j&limit=2", 200, &spans)
	if len(spans.Spans) != 2 {
		t.Fatalf("spans = %+v", spans)
	}

	id := store.Search(Query{Limit: 1})[0].TraceID
	var otlp struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Spans []struct {
					TraceID string `json:"traceId"`
					Name    string
				}
			}
		}
	}
	getJSON(t, h, "/api/traces/"+id+"?format=otlp", 200, &otlp)
	if len(otlp.ResourceSpans) != 1 || len(otlp.ResourceSpans[0].ScopeSpans[0].Spans) != 1 || otlp.ResourceSpans[0].ScopeSpans[0].Spans[0].TraceID != id {
		t.Fatalf("otlp = %+v", otlp)
	}
	getJSON(t, h, "/api/traces/"+id+"?format=xml", 400, nil)
}

func TestSecretsAreRedacted(t *testing.T) {
	for key, want := range map[string]bool{
		"api_key": true, "X-Api-Key": true, "http.authorization": true, "password": true, "token": true, "Cookie": true,
		"tokens_in": false, "tokens_out": false, "max_tokens": false, "model": false, "key": false, "author": false,
	} {
		if got := IsSecretKey(key); got != want {
			t.Errorf("IsSecretKey(%q) = %v, want %v", key, got, want)
		}
	}

	store := NewMemoryStore(10)
	ctx := WithRecorder(context.Background(), store)
	_, s := Start(ctx, KindLLM, "call",
		WithAttrs(map[string]any{"api_key": "sk-live-123", AttrTokensIn: 12}),
		WithInput(map[string]any{"prompt": "hi", "headers": map[string]any{"Authorization": "Bearer abc"}}))
	s.SetAttr("password", "hunter2")
	s.AddEvent("retry", map[string]any{"token": "t-1", "attempt": 2})
	s.SetOutput(`{"text":"ok","access_token":"zzz"}`)
	s.End(nil)

	got, _ := store.Span(s.TraceID, s.SpanID)
	if got.Attrs["api_key"] != Redacted || got.Attrs["password"] != Redacted || got.Attrs[AttrTokensIn] != 12 {
		t.Fatalf("attrs = %+v", got.Attrs)
	}
	if got.Events[0].Attrs["token"] != Redacted || got.Events[0].Attrs["attempt"] != 2 {
		t.Fatalf("event attrs = %+v", got.Events[0].Attrs)
	}
	for _, text := range []string{got.Input, got.Output} {
		if strings.Contains(text, "Bearer abc") || strings.Contains(text, "zzz") || !strings.Contains(text, Redacted) {
			t.Fatalf("preview not redacted: %s", text)
		}
	}
	if !strings.Contains(got.Input, `"prompt":"hi"`) {
		t.Fatalf("input lost its other fields: %s", got.Input)
	}
	// Plain text and JSON without secret keys pass through unchanged.
	if p := preview(`{ "a": 1 }`); p != `{ "a": 1 }` {
		t.Fatalf("unchanged JSON = %q", p)
	}
	if p := preview("token: abc"); p != "token: abc" {
		t.Fatalf("plain text = %q", p)
	}
}
