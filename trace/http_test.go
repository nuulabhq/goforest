package trace

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func seedStore(t *testing.T) (*MemoryStore, *Span, *Span) {
	t.Helper()
	store := NewMemoryStore(10)
	ctx := WithRecorder(context.Background(), store)
	ctx, job := Start(ctx, KindJob, "send_email", WithAttrs(map[string]any{AttrJobID: "j1"}))
	_, step := Start(ctx, KindStep, "charge")
	step.End(errors.New("card declined"))
	job.End(nil)
	_, other := Start(WithRecorder(context.Background(), store), KindWorkflow, "onboarding")
	other.End(nil)
	return store, job, step
}

func getJSON(t *testing.T, h http.Handler, target string, wantStatus int, out any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	if rec.Code != wantStatus {
		t.Fatalf("GET %s = %d, want %d: %s", target, rec.Code, wantStatus, rec.Body.String())
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("decode %s: %v", target, err)
		}
	}
}

func TestHandlerRoutes(t *testing.T) {
	store, job, step := seedStore(t)
	h := Handler(store)

	var list struct{ Traces []Summary }
	getJSON(t, h, "/api/traces", 200, &list)
	if len(list.Traces) != 2 {
		t.Fatalf("list = %d traces", len(list.Traces))
	}
	getJSON(t, h, "/?kind=job", 200, &list) // mounted with StripPrefix
	if len(list.Traces) != 1 || list.Traces[0].Root.Name != "send_email" {
		t.Fatalf("kind filter = %+v", list.Traces)
	}
	getJSON(t, h, "/api/traces?status=error&q=declined&attr=job_id:j1&since="+url.QueryEscape(time.Now().Add(-time.Minute).Format(time.RFC3339))+"&limit=5", 200, &list)
	if len(list.Traces) != 1 || list.Traces[0].Errors != 1 {
		t.Fatalf("combined filter = %+v", list.Traces)
	}
	getJSON(t, h, "/api/traces?since=1h", 200, &list)
	if len(list.Traces) != 2 {
		t.Fatalf("since duration = %d", len(list.Traces))
	}
	getJSON(t, h, "/api/traces?since=2999-01-01T00:00:00Z", 200, &list)
	if len(list.Traces) != 0 {
		t.Fatal("future since should match nothing")
	}
	getJSON(t, h, "/api/traces?attr=nocolon", 400, nil)
	getJSON(t, h, "/api/traces?since=yesterday", 400, nil)
	getJSON(t, h, "/api/traces?limit=-1", 400, nil)

	var tr struct {
		TraceID string     `json:"trace_id"`
		Spans   []SpanData `json:"spans"`
	}
	getJSON(t, h, "/api/traces/"+job.TraceID, 200, &tr)
	if tr.TraceID != job.TraceID || len(tr.Spans) != 2 || tr.Spans[1].ParentID != job.SpanID {
		t.Fatalf("trace = %+v", tr)
	}
	var sd SpanData
	getJSON(t, h, "/api/traces/"+job.TraceID+"/spans/"+step.SpanID, 200, &sd)
	if sd.Name != "charge" || sd.Status != StatusError {
		t.Fatalf("span = %+v", sd)
	}
	getJSON(t, h, "/api/traces/nope", 404, nil)
	getJSON(t, h, "/api/traces/"+job.TraceID+"/spans/nope", 404, nil)
	getJSON(t, h, "/api/traces/a/b", 404, nil)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/traces", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST = %d", rec.Code)
	}
}

func TestHandlerStream(t *testing.T) {
	old := streamHeartbeat
	streamHeartbeat = 20 * time.Millisecond
	defer func() { streamHeartbeat = old }()

	store, job, _ := seedStore(t)
	srv := httptest.NewServer(Handler(store))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/traces/stream?trace_id="+job.TraceID, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}

	lines := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()

	// Live update for the same trace after the replay; one for another trace is filtered out.
	rctx := WithRecorder(context.Background(), store)
	_, unrelated := Start(rctx, KindJob, "unrelated")
	unrelated.End(nil)
	_, live := Start(ContextWithSpan(rctx, job), KindTool, "live_tool")
	live.End(nil)

	var spans []SpanData
	sawPing := false
	deadline := time.After(3 * time.Second)
	for len(spans) < 4 || !sawPing { // 2 replayed + live start + live end
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatal("stream closed early")
			}
			if l == ": ping" {
				sawPing = true
			}
			if strings.HasPrefix(l, "data: ") {
				var s SpanData
				if err := json.Unmarshal([]byte(strings.TrimPrefix(l, "data: ")), &s); err != nil {
					t.Fatal(err)
				}
				if s.TraceID != job.TraceID {
					t.Fatalf("filtered stream leaked trace %s", s.TraceID)
				}
				spans = append(spans, s)
			}
		case <-deadline:
			t.Fatalf("got %d spans, ping=%v", len(spans), sawPing)
		}
	}
	if spans[3].Name != "live_tool" || spans[3].Status != StatusOK {
		t.Fatalf("live span = %+v", spans[3])
	}

	// Client disconnect ends the handler and its subscription.
	cancel()
	waitFor(t, func() bool {
		store.mu.RLock()
		defer store.mu.RUnlock()
		return len(store.subs) == 0
	})
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not met")
}

func TestMiddleware(t *testing.T) {
	store := NewMemoryStore(10)
	SetRecorder(store)
	defer SetRecorder(nil)

	mux := http.NewServeMux()
	var inner *Span
	mux.HandleFunc("GET /api/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		inner = FromContext(r.Context())
		_, _ = w.Write([]byte("hello"))
	})
	mux.HandleFunc("/boom", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusBadGateway)
	})
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if FromContext(r.Context()) != nil {
			t.Error("health check should not be traced")
		}
	})
	h := Middleware(mux)

	parent := "4bf92f3577b34da6a3ce929d0e0e4736"
	req := httptest.NewRequest(http.MethodGet, "/api/jobs/42", nil)
	req.Header.Set("traceparent", "00-"+parent+"-00f067aa0ba902b7-01")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if inner == nil || inner.TraceID != parent || inner.ParentID != "00f067aa0ba902b7" {
		t.Fatalf("traceparent not honored: %+v", inner)
	}
	if rec.Header().Get("X-Trace-Id") != parent {
		t.Fatal("X-Trace-Id header missing")
	}
	sd, _ := store.Span(parent, inner.SpanID)
	if sd.Kind != KindHTTP || sd.Name != "GET /api/jobs/{id}" || sd.Attrs[AttrHTTPRoute] != "/api/jobs/{id}" ||
		sd.Attrs[AttrHTTPStatus] != 200 || sd.Attrs[AttrHTTPBytes] != int64(5) || sd.Status != StatusOK {
		t.Fatalf("http span = %+v", sd)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/boom", nil))
	res := store.Search(Query{Kind: KindHTTP, Status: StatusError})
	if len(res) != 1 || res[0].Root.Attrs[AttrHTTPStatus] != http.StatusBadGateway {
		t.Fatalf("5xx span = %+v", res)
	}

	before := len(store.Search(Query{}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/health", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/traces/stream", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/traces?limit=5", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/traces/abc/spans/def", nil))
	polled := httptest.NewRequest(http.MethodGet, "/api/jobs/42", nil)
	polled.Header.Set(ClientHeader, "console")
	h.ServeHTTP(httptest.NewRecorder(), polled)
	if after := len(store.Search(Query{})); after != before {
		t.Fatalf("skipped routes recorded spans: %d → %d", before, after)
	}

	// A marked client's writes are still traced.
	write := httptest.NewRequest(http.MethodPost, "/boom", nil)
	write.Header.Set(ClientHeader, "console")
	h.ServeHTTP(httptest.NewRecorder(), write)
	if after := len(store.Search(Query{})); after != before+1 {
		t.Fatalf("marked write not traced: %d → %d", before, after)
	}

	// Workflow webhook tokens are redacted.
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/.well-known/workflow/v1/webhook/s3cr3t", nil))
	if len(store.Search(Query{Text: "s3cr3t"})) != 0 || len(store.Search(Query{Attr: map[string]string{AttrHTTPPath: "/.well-known/workflow/v1/webhook/{token}"}})) != 1 {
		t.Fatal("webhook token leaked into the trace")
	}

	// Panics are recorded and re-raised.
	ph := Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("kaboom") }))
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("panic swallowed")
			}
		}()
		ph.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/p", nil))
	}()
	if len(store.Search(Query{Text: "kaboom"})) != 1 {
		t.Fatal("panic span missing")
	}
}

func TestMiddlewarePassThroughWithoutRecorder(t *testing.T) {
	SetRecorder(nil)
	called := false
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if FromContext(r.Context()) != nil {
			t.Error("span without recorder")
		}
		if _, ok := w.(*statusWriter); ok {
			t.Error("writer wrapped without recorder")
		}
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if !called || rec.Header().Get("X-Trace-Id") != "" {
		t.Fatal("pass-through failed")
	}
}
