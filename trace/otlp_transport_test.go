package trace

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

func testCollector(t *testing.T, cfg OTLPConfig, handler http.HandlerFunc) *OTLPExporter {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	cfg.Endpoint = srv.URL + "/api"
	cfg.FlushInterval = time.Hour
	e, err := NewOTLPExporter(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Shutdown(context.Background()) })
	return e
}

func TestOTLPHTTPResponse(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		dropped    int64
	}{
		{"partial", `{"partialSuccess":{"rejectedSpans":"1","errorMessage":"private"}}`, 200, 1},
		{"snake case", `{"partial_success":{"rejected_spans":2}}`, 200, 2},
		{"warning", `{"partialSuccess":{"rejectedSpans":"0","errorMessage":"private"}}`, 200, 0},
		{"unknown field", `{"accepted_spans":2}`, 200, 0},
		{"negative", `{"partialSuccess":{"rejectedSpans":"-1"}}`, 200, 2},
		{"impossible", `{"partialSuccess":{"rejectedSpans":"3"}}`, 200, 2},
		{"invalid", `{"partialSuccess":{"rejectedSpans":"private"}}`, 200, 2},
		{"empty", "", 204, 0},
		{"backend failure", "private", 503, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := OTLPConfig{AIMetadata: true, Headers: map[string]string{"X-API-Key": "private"}, ResourceAttrs: map[string]string{"fi.project.id": "forest-demo"}}
			e := testCollector(t, cfg, func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				if err != nil || bytes.Contains(b, []byte("private")) || !bytes.Contains(b, []byte("forest-demo")) ||
					!bytes.Contains(b, []byte("gen_ai.provider.name")) || r.Header.Get("X-API-Key") != "private" || r.URL.Path != "/api/v1/traces" {
					t.Errorf("unexpected request: %v %s", err, b)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			cfg.Headers["X-API-Key"] = "changed"
			cfg.ResourceAttrs["fi.project.id"] = "changed"
			s := aiTestSpan()
			e.OnEnd(s)
			e.OnEnd(s)
			s.Attrs[AttrModel] = "private"
			err := e.Flush(t.Context())
			if (err != nil) != (tc.dropped > 0) || (err != nil && strings.Contains(err.Error(), "private")) ||
				e.Exported() != 2-tc.dropped || e.Dropped() != tc.dropped {
				t.Fatalf("err %v, exported %d dropped %d", err, e.Exported(), e.Dropped())
			}
		})
	}
}

func TestOTLPHTTPProtobuf(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "http://localhost:4318")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "")
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	cfg, ok := OTLPConfigFromEnv()
	if !ok || !cfg.HTTPProtobuf || cfg.GRPC {
		t.Fatal("missing HTTP protobuf settings")
	}
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "http/json")
	if cfg, _ := OTLPConfigFromEnv(); cfg.HTTPProtobuf || cfg.GRPC {
		t.Fatal("trace protocol must override generic setting")
	}
	if _, err := NewOTLPExporter(OTLPConfig{Endpoint: "http://localhost", GRPC: true, HTTPProtobuf: true}); err == nil {
		t.Fatal("ambiguous protocol accepted")
	}
	resp, err := proto.Marshal(&collector.ExportTraceServiceResponse{
		PartialSuccess: &collector.ExportTracePartialSuccess{RejectedSpans: 1, ErrorMessage: "private"},
	})
	if err != nil {
		t.Fatal(err)
	}
	e := testCollector(t, OTLPConfig{HTTPProtobuf: true, AIMetadata: true}, func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		var req collector.ExportTraceServiceRequest
		if err != nil || r.Header.Get("Content-Type") != "application/x-protobuf" || bytes.Contains(data, []byte("private")) ||
			proto.Unmarshal(data, &req) != nil || len(req.ResourceSpans) != 1 || len(req.ResourceSpans[0].ScopeSpans) != 1 {
			t.Error("invalid HTTP protobuf request")
			return
		}
		spans := req.ResourceSpans[0].ScopeSpans[0].Spans
		if len(spans) != 2 || len(spans[0].TraceId) != 16 || len(spans[0].ParentSpanId) != 8 || spans[0].Name != "chat" {
			t.Errorf("unexpected protobuf spans %v", spans)
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
		_, _ = w.Write(resp)
	})
	e.OnEnd(aiTestSpan())
	e.OnEnd(aiTestSpan())
	if err := e.Shutdown(t.Context()); err == nil || strings.Contains(err.Error(), "private") || e.Exported() != 1 || e.Dropped() != 1 {
		t.Fatalf("partial protobuf response: %v, exported %d dropped %d", err, e.Exported(), e.Dropped())
	}
}

type partialCollector struct {
	collector.UnimplementedTraceServiceServer
}

func (partialCollector) Export(_ context.Context, req *collector.ExportTraceServiceRequest) (*collector.ExportTraceServiceResponse, error) {
	return &collector.ExportTraceServiceResponse{
		PartialSuccess: &collector.ExportTracePartialSuccess{RejectedSpans: 1, ErrorMessage: "private"},
	}, nil
}

func TestOTLPGRPCPartialSuccess(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	collector.RegisterTraceServiceServer(srv, partialCollector{})
	go srv.Serve(ln)
	defer srv.Stop()
	e, err := NewOTLPExporter(OTLPConfig{GRPC: true, Endpoint: "http://" + ln.Addr().String(), AIMetadata: true})
	if err != nil {
		t.Fatal(err)
	}
	e.OnEnd(aiTestSpan())
	e.OnEnd(aiTestSpan())
	if err := e.Shutdown(t.Context()); err == nil || strings.Contains(err.Error(), "private") || e.Exported() != 1 || e.Dropped() != 1 {
		t.Fatalf("partial gRPC response: %v, exported %d dropped %d", err, e.Exported(), e.Dropped())
	}
}

func TestOTLPStopsRedirectAndReportsBackgroundFailure(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("collector redirected a trace") }))
	defer other.Close()
	var calls atomic.Int64
	client := &http.Client{}
	e := testCollector(t, OTLPConfig{Client: client, BatchSize: 1, Headers: map[string]string{"X-API-Key": "private"}}, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		}
	})
	e.OnEnd(aiTestSpan())
	e.OnEnd(aiTestSpan())
	if err := e.Flush(t.Context()); err == nil || !strings.Contains(err.Error(), "307") || e.Dropped() != 1 || e.Exported() != 1 {
		t.Fatalf("missed earlier batch failure: %v, dropped %d exported %d", err, e.Dropped(), e.Exported())
	}
	if err := e.Flush(t.Context()); err != nil || e.Err() != nil || client.CheckRedirect != nil {
		t.Fatal("stale failure or caller HTTP client mutated")
	}
}

func TestOTLPShutdownAccounting(t *testing.T) {
	e := testCollector(t, OTLPConfig{QueueSize: 16}, func(http.ResponseWriter, *http.Request) {})
	s := aiTestSpan()
	e.OnEnd(s)
	var wg sync.WaitGroup
	const writers = 8
	for range writers {
		wg.Go(func() {
			for range 128 {
				e.OnEnd(s)
			}
		})
	}
	if err := e.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if n := e.Exported() + e.Dropped(); n != 1+writers*128 {
		t.Fatalf("only %d spans accounted for", n)
	}
}
