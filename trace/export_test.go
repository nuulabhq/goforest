package trace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestPropagation(t *testing.T) {
	store := NewMemoryStore(10)
	ctx, parent := Start(WithRecorder(context.Background(), store), KindHTTP, "req")

	carrier := map[string]string{}
	Inject(ctx, carrier)
	if carrier[TraceParentKey] != "00-"+parent.TraceID+"-"+parent.SpanID+"-01" || TraceParent(ctx) != carrier[TraceParentKey] {
		t.Fatalf("carrier = %v", carrier)
	}
	tid, sid, ok := Extract(carrier)
	if !ok || tid != parent.TraceID || sid != parent.SpanID {
		t.Fatal("round trip failed")
	}

	// A child started in another process (fresh context) continues the trace.
	_, child := Start(WithRecorder(context.Background(), store), KindJob, "work", ExtractOption(carrier))
	if child.TraceID != parent.TraceID || child.ParentID != parent.SpanID {
		t.Fatal("ExtractOption did not link")
	}

	// Only a W3C header (another system), case-insensitive keys.
	tid, sid, ok = Extract(map[string]string{"Traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"})
	if !ok || tid != "4bf92f3577b34da6a3ce929d0e0e4736" || sid != "00f067aa0ba902b7" {
		t.Fatal("W3C extract failed")
	}
	// Non-W3C ids still round-trip through the forest keys.
	c2 := map[string]string{}
	InjectIDs("run-123", "step-1", c2)
	if _, has := c2[TraceParentKey]; has {
		t.Fatal("invalid ids must not produce a traceparent")
	}
	if tid, sid, ok = Extract(c2); !ok || tid != "run-123" || sid != "step-1" {
		t.Fatal("raw id round trip failed")
	}

	for _, bad := range []string{"", "00-abc-def-01", "ff-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-x"} {
		if _, _, ok := ParseTraceParent(bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	if _, _, ok := ParseTraceParent("01-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01-future"); !ok {
		t.Error("future versions may append fields")
	}

	h := http.Header{}
	InjectHeader(ctx, h)
	if tid, _, ok := ExtractHeader(h); !ok || tid != parent.TraceID {
		t.Fatal("header round trip failed")
	}
	Inject(context.Background(), carrier) // no span: no-op, no panic
	if _, _, ok := Extract(nil); ok {
		t.Fatal("nil carrier")
	}
	if opt := ExtractOption(nil); opt == nil {
		t.Fatal("ExtractOption must never be nil")
	}
}

func TestFileRecorderRotateAndLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "traces", "spans.jsonl")
	fr, err := NewFileRecorder(FileRecorderOptions{Path: path, MaxBytes: 2048, MaxFiles: 3, FlushInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithRecorder(context.Background(), Multi{fr})

	var ids []string
	for i := 0; i < 20; i++ {
		jctx, job := Start(ctx, KindJob, fmt.Sprintf("job-%d", i), WithAttrs(map[string]any{AttrJobID: i}))
		_, step := Start(jctx, KindStep, "s")
		step.End(nil)
		job.End(nil)
		ids = append(ids, job.TraceID)
	}
	// One span left running across the "restart".
	_, open := Start(ctx, KindWorkflow, "awaiting")
	open.AddEvent("await.signal", nil)
	if err := fr.Close(); err != nil {
		t.Fatal(err)
	}
	open.End(nil) // after Close: dropped, no panic

	if _, err := os.Stat(path + ".1"); err != nil {
		t.Fatal("expected a rotated file")
	}
	if _, err := os.Stat(path + ".4"); err == nil {
		t.Fatal("MaxFiles not honored")
	}

	store, err := RestoreMemoryStore(path, 100, LoadOptions{MaxFiles: 3})
	if err != nil {
		t.Fatal(err)
	}
	// Old traces may have rotated out; the newest ones must be whole.
	last := ids[len(ids)-1]
	spans, ok := store.Trace(last)
	if !ok || len(spans) != 2 || spans[0].Status != StatusOK || spans[1].ParentID != spans[0].SpanID {
		t.Fatalf("restored trace = %+v", spans)
	}
	w, ok := store.Trace(open.TraceID)
	if !ok || w[0].Status != StatusCancelled || w[0].End.IsZero() {
		t.Fatalf("interrupted span = %+v", w)
	}
	if _, ok := store.Trace(ids[0]); ok {
		t.Log("oldest trace survived rotation (fine if files were large enough)")
	}

	keep := NewMemoryStore(100)
	if _, err := LoadFile(path, keep, LoadOptions{MaxFiles: 3, KeepRunning: true}); err != nil {
		t.Fatal(err)
	}
	if w, _ := keep.Trace(open.TraceID); w[0].Status != StatusRunning {
		t.Fatal("KeepRunning ignored")
	}

	// A torn trailing line is ignored, and appending after reopen works.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString(`{"trace_id":"x","span_`)
	f.Close()
	if _, err := LoadFile(path, NewMemoryStore(10)); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFile(filepath.Join(dir, "missing.jsonl"), NewMemoryStore(10)); err != nil {
		t.Fatal("missing files should load as empty")
	}
	if _, err := NewFileRecorder(FileRecorderOptions{}); err == nil {
		t.Fatal("empty path accepted")
	}
}

func TestFileRecorderSkipRunning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	fr, err := NewFileRecorder(FileRecorderOptions{Path: path, SkipRunning: true})
	if err != nil {
		t.Fatal(err)
	}
	_, s := Start(WithRecorder(context.Background(), fr), KindTool, "t")
	s.End(errors.New("bad"))
	if err := fr.Flush(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	var sd SpanData
	if err := json.Unmarshal(b, &sd); err != nil || sd.Status != StatusError {
		t.Fatalf("file = %s", b)
	}
	_ = fr.Close()
}

func TestOTLPExporter(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	var headers []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/traces" || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "bad request", 400)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		mu.Lock()
		bodies = append(bodies, m)
		headers = append(headers, r.Header.Clone())
		mu.Unlock()
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()

	exp, err := NewOTLPExporter(OTLPConfig{Endpoint: srv.URL + "/", Headers: map[string]string{"x-honeycomb-team": "k"},
		ServiceName: "svc", ResourceAttrs: map[string]string{"deployment.environment": "test"}, BatchSize: 2, FlushInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithRecorder(context.Background(), exp)
	ctx, root := Start(ctx, KindHTTP, "GET /x", WithAttrs(map[string]any{AttrHTTPMethod: "GET", AttrHTTPStatus: 200}))
	_, llm := Start(ctx, KindLLM, "openai gpt", WithAttrs(map[string]any{AttrProvider: "openai", AttrModel: "gpt", AttrTokensIn: 10,
		AttrCostUSD: 0.5, "tags": []string{"a"}, "ok": true}), WithInput("hi"))
	llm.AddEvent("failover", map[string]any{"to": "anthropic"})
	llm.End(errors.New("rate limited"))
	root.End(nil)
	_, custom := Start(WithRecorder(context.Background(), exp), KindJob, "j", WithTraceID("run-42"))
	custom.End(nil)

	if err := exp.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if exp.Exported() != 3 || exp.Dropped() != 0 {
		t.Fatalf("exported=%d dropped=%d", exp.Exported(), exp.Dropped())
	}
	mu.Lock()
	if len(bodies) != 2 || headers[0].Get("x-honeycomb-team") != "k" { // BatchSize 2 → two requests
		t.Fatalf("requests = %d", len(bodies))
	}
	mu.Unlock()

	enc := EncodeOTLP([]SpanData{llm.Snapshot(), custom.Snapshot()}, "svc", nil)
	b, _ := json.Marshal(enc)
	var req struct {
		ResourceSpans []struct {
			Resource struct {
				Attributes []struct{ Key string } `json:"attributes"`
			} `json:"resource"`
			ScopeSpans []struct {
				Spans []struct {
					TraceID, SpanID, ParentSpanID, Name string
					Kind                                int
					StartTimeUnixNano, EndTimeUnixNano  string
					Attributes                          []struct {
						Key   string
						Value map[string]any
					}
					Events []struct{ Name string }
					Status struct {
						Code    int
						Message string
					}
				}
			}
		}
	}
	if err := json.Unmarshal(b, &req); err != nil {
		t.Fatal(err)
	}
	sp := req.ResourceSpans[0].ScopeSpans[0].Spans
	l := sp[0]
	if l.TraceID != root.TraceID || l.ParentSpanID != root.SpanID || l.Kind != 3 || l.Status.Code != 2 || l.Status.Message != "rate limited" ||
		len(l.Events) != 1 || l.StartTimeUnixNano == "" || l.EndTimeUnixNano == "" {
		t.Fatalf("llm span = %+v", l)
	}
	attrs := map[string]map[string]any{}
	for _, a := range l.Attributes {
		attrs[a.Key] = a.Value
	}
	if attrs["tokens_in"]["intValue"] != "10" || attrs["cost_usd"]["doubleValue"] != 0.5 || attrs["ok"]["boolValue"] != true ||
		attrs["gen_ai.system"]["stringValue"] != "openai" || attrs["forest.input"]["stringValue"] != "hi" || attrs["tags"]["arrayValue"] == nil {
		t.Fatalf("attrs = %v", attrs)
	}
	if c := sp[1]; len(c.TraceID) != 32 || c.TraceID == "run-42" || c.Kind != 5 {
		t.Fatalf("custom trace id not normalized: %+v", c)
	}

	if err := exp.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	exp.OnEnd(custom.Snapshot()) // after shutdown: dropped, no panic
	if exp.Dropped() != 1 {
		t.Fatal("post-shutdown span should be dropped")
	}
}

func TestOTLPExporterErrorsAndEnv(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "quota", http.StatusTooManyRequests)
	}))
	defer srv.Close()
	exp, _ := NewOTLPExporter(OTLPConfig{Endpoint: srv.URL + "/v1/traces"})
	_, s := Start(WithRecorder(context.Background(), exp), KindTool, "t")
	s.End(nil)
	if err := exp.Flush(context.Background()); err == nil || exp.Dropped() != 1 {
		t.Fatalf("flush err=%v dropped=%d", err, exp.Dropped())
	}
	_ = exp.Shutdown(context.Background())

	if _, err := NewOTLPExporter(OTLPConfig{}); err == nil {
		t.Fatal("empty endpoint accepted")
	}

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	if _, ok := OTLPConfigFromEnv(); ok {
		t.Fatal("no endpoint should disable export")
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://tempo:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "a=1, b = 2")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_HEADERS", "b=3")
	t.Setenv("OTEL_SERVICE_NAME", "api")
	cfg, ok := OTLPConfigFromEnv()
	if !ok || cfg.Endpoint != "http://tempo:4318" || cfg.Headers["a"] != "1" || cfg.Headers["b"] != "3" || cfg.ServiceName != "api" {
		t.Fatalf("env cfg = %+v", cfg)
	}
}

type selfTracing struct{}

func (selfTracing) TracesLLMCalls() bool { return true }

func TestLLMHelpers(t *testing.T) {
	store := NewMemoryStore(10)
	ctx := WithRecorder(context.Background(), store)
	if _, s := StartLLM(ctx, selfTracing{}, "x"); s != nil || !TracesLLM(selfTracing{}) {
		t.Fatal("self-tracing clients must not be wrapped")
	}
	if _, s := StartLLM(context.Background(), struct{}{}, "x"); s != nil {
		t.Fatal("no recorder: no span")
	}
	_, s := StartLLM(ctx, struct{}{}, "llm")
	s.SetUsage(3, 4, 0)
	s.End(nil)
	sd := s.Snapshot()
	if sd.Kind != KindLLM || sd.Attrs[AttrTokensIn] != 3 || sd.Attrs["tokens_total"] != 7 {
		t.Fatalf("llm span = %+v", sd)
	}
	var nilSpan *Span
	nilSpan.SetUsage(1, 1, 2) // nil-safe
	if !Enabled(ctx) || Enabled(context.Background()) {
		t.Fatal("Enabled wrong")
	}
}
