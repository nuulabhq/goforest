package aitrace_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/aitrace"
	"github.com/nuulabhq/goforest/trace"
	collector "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

func TestHTTPInteroperability(t *testing.T) {
	for _, backend := range []string{"langfuse", "phoenix", "trajectdb", "otlp"} {
		t.Run(backend, func(t *testing.T) {
			sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := "/v1/traces"
				if backend == "langfuse" {
					path = "/api/public/otel/v1/traces"
				}
				if r.Method != "POST" || r.URL.Path != path {
					t.Errorf("unexpected endpoint %s", r.URL.Path)
				}
				data, err := io.ReadAll(r.Body)
				if err != nil || bytes.Contains(data, []byte("PRIVATE")) || !bytes.Contains(data, []byte("trail_status")) {
					t.Error("missing tool or exposed content")
				}
				if backend == "langfuse" || backend == "phoenix" {
					var request collector.ExportTraceServiceRequest
					if r.Header.Get("Content-Type") != "application/x-protobuf" || proto.Unmarshal(data, &request) != nil || len(request.ResourceSpans) != 1 || r.Header.Get("Authorization") != "Bearer test" {
						t.Error("invalid binary OTLP request or auth")
					}
					if backend == "langfuse" && (r.Header.Get("langfuse-project-id") != "demo" || r.Header.Get("x-langfuse-ingestion-version") != "4") {
						t.Error("missing ingestion headers")
					}
					if backend == "phoenix" && (!bytes.Contains(data, []byte("openinference.project.name")) || !bytes.Contains(data, []byte("test-rangers"))) {
						t.Error("missing Phoenix project")
					}
				} else {
					if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("X-API-Key") != "test" {
						t.Error("invalid OTLP/JSON request")
					}
					if backend == "trajectdb" && !bytes.Contains(data, []byte("test-rangers")) {
						t.Error("missing TrajectDB project")
					}
					io.WriteString(w, `{"partialSuccess":{}}`)
				}
			}))
			defer sink.Close()
			for k, v := range map[string]string{
				"FOREST_AI_BACKEND": backend, "OTEL_SERVICE_NAME": "trails",
				"LANGFUSE_BASE_URL": sink.URL + "/", "LANGFUSE_PROJECT_ID": "demo", "LANGFUSE_SECRET_KEY": "test",
				"PHOENIX_COLLECTOR_ENDPOINT": sink.URL, "PHOENIX_API_KEY": "test", "PHOENIX_PROJECT_NAME": "test-rangers",
				"TRAJECTDB_URL": sink.URL, "TRAJECTDB_API_KEY": "test", "TRAJECTDB_PROJECT_ID": "test-rangers",
				"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": sink.URL + "/v1/traces", "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL": "http/json",
				"OTEL_EXPORTER_OTLP_TRACES_HEADERS": "X-API-Key=test", "OTEL_EXPORTER_OTLP_HEADERS": "",
			} {
				t.Setenv(k, v)
			}
			out, err := aitrace.FromEnv()
			if err != nil {
				t.Fatal(err)
			}
			defer out.Shutdown(t.Context())
			local := trace.NewMemoryStore(1)
			app := forest.New(nil).UseInterceptors(aitrace.Interceptor(out))
			app.Router().GET("/PRIVATE", func(c *forest.Ctx) error {
				_, tool := trace.Start(c.Context(), trace.KindTool, "PRIVATE name", trace.WithInput("PRIVATE input"))
				tool.SetAttr(trace.AttrTool, "trail_status")
				tool.SetOutput("PRIVATE output")
				tool.End(nil)
				return c.Text(200, "ok")
			})
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(trace.WithRecorder(t.Context(), local), "GET", "/PRIVATE", nil)
			app.ServeHTTP(rec, req)
			if rec.Code != 200 {
				t.Fatal(rec.Code, rec.Body.String())
			}
			if err := out.Shutdown(t.Context()); err != nil || out.Exported() != 2 {
				t.Fatalf("sent %d spans, %v", out.Exported(), err)
			}
			if spans, ok := local.Trace(rec.Header().Get("X-Trace-ID")); !ok || len(spans) != 2 {
				t.Fatal("lost original local recorder")
			}
		})
	}
}

func TestConfigurationErrors(t *testing.T) {
	for _, provider := range []string{"", "other", "otlp", "langfuse", "phoenix", "trajectdb"} {
		t.Setenv("FOREST_AI_BACKEND", provider)
		t.Setenv("LANGFUSE_BASE_URL", "https://example.org")
		t.Setenv("LANGFUSE_PROJECT_ID", "")
		t.Setenv("LANGFUSE_SECRET_KEY", "SENSITIVE-VALUE")
		t.Setenv("PHOENIX_COLLECTOR_ENDPOINT", "http://example.org/?key=SENSITIVE-VALUE")
		t.Setenv("TRAJECTDB_PROJECT_ID", "")
		t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "https://example.org")
		t.Setenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "SENSITIVE-VALUE")
		if x, err := aitrace.FromEnv(); err == nil {
			x.Shutdown(t.Context())
			t.Fatal("bad configuration accepted", provider)
		} else if strings.Contains(err.Error(), "SENSITIVE-VALUE") {
			t.Error("secret in error")
		}
	}
}
