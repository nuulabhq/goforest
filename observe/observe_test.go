package observe_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/metrics"
	"github.com/nuulabhq/goforest/observe"
	foresttest "github.com/nuulabhq/goforest/testing"
	"github.com/nuulabhq/goforest/trace"
)

type demoCtrl struct {
	logger *slog.Logger
}

func newDemoCtrl(l *slog.Logger) *demoCtrl { return &demoCtrl{logger: l} }

func (c *demoCtrl) Routes(r *forest.Router) {
	r.GET("/orders/:id", func(ctx *forest.Ctx) error {
		c.logger.InfoContext(ctx.Context(), "loading order", "order_id", ctx.Param("id"))
		if ctx.Param("id") == "fail" {
			c.logger.ErrorContext(ctx.Context(), "order lookup failed", "order_id", "fail")
			return forest.InternalServerError("order boom")
		}
		return ctx.OK(map[string]string{"id": ctx.Param("id")})
	}).Summary("Get order by ID")
}

func TestObserve3ZoomAPMLogTraceCorrelationMetricsHealthAndGraph(t *testing.T) {
	var logBuf bytes.Buffer
	correlatedLogger := trace.NewLogger(&logBuf, true, slog.LevelInfo)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	m := metrics.NewMetrics()
	col := observe.NewCollector(nil)

	ordersMod := forest.NewModule("orders").Controllers(newDemoCtrl)

	ta := foresttest.New(t, []*forest.Module{
		observe.Module(observe.ModuleOptions{Collector: col}),
		metrics.Module(m),
		ordersMod,
	},
		forest.WithName("observe-demo"),
		forest.WithLogger(correlatedLogger),
		forest.WithHealthChecks(
			forest.MemoryHealthCheck(8<<30), // 8GB ceiling -> passes
			forest.GoroutineHealthCheck(10_000),
			forest.HTTPPingHealthCheck("upstream", upstream.URL),
		),
	)
	ta.App().Use(forest.RequestID(), forest.Logger(correlatedLogger))
	ta.App().UseInterceptors(trace.Interceptor(), metrics.Interceptor(m))

	// Execute 2 successful requests + 1 failing request
	resOK := ta.Get("/orders/42").Do().ExpectStatus(http.StatusOK)
	traceID := resOK.Rec.Header().Get("X-Trace-ID")
	if traceID == "" {
		t.Fatalf("expected X-Trace-ID header")
	}
	ta.Get("/orders/99").Do().ExpectStatus(http.StatusOK)
	ta.Get("/orders/fail").Do().ExpectStatus(http.StatusInternalServerError)

	// 1. Verify Trace-Correlated JSON slog output includes trace_id & span_id!
	logText := logBuf.String()
	if !strings.Contains(logText, `"trace_id":"`+traceID+`"`) || !strings.Contains(logText, `"span_id":"`) {
		t.Fatalf("expected trace_id and span_id in correlated JSON logs:\n%s", logText)
	}

	// 2. Zoom Level 1: /api/observe/analytics
	var analytics struct {
		Operations []observe.OperationSummary `json:"operations"`
	}
	ta.Get("/api/observe/analytics").Do().ExpectStatus(http.StatusOK).DecodeJSON(&analytics)
	var orderOp *observe.OperationSummary
	for i := range analytics.Operations {
		if analytics.Operations[i].Operation == "GET /orders/:id" {
			orderOp = &analytics.Operations[i]
		}
	}
	if orderOp == nil || orderOp.Count != 3 || orderOp.Errors != 1 {
		t.Fatalf("expected GET /orders/:id count=3 errors=1, got %+v", orderOp)
	}

	// 3. Zoom Level 2: /api/observe/operations?name=GET+/orders/:id
	var opDetail observe.OperationDetail
	ta.Get("/api/observe/operations").Query("name", "GET /orders/:id").Do().
		ExpectStatus(http.StatusOK).DecodeJSON(&opDetail)
	if len(opDetail.Executions) != 3 || len(opDetail.Errors) != 1 {
		t.Fatalf("unexpected operation detail: %+v", opDetail)
	}

	// 4. Zoom Level 3: /api/observe/executions/:trace_id
	var execDetail observe.ExecutionDetail
	ta.Get("/api/observe/executions/" + traceID).Do().ExpectStatus(http.StatusOK).DecodeJSON(&execDetail)
	if execDetail.TraceID != traceID || execDetail.SpanCount == 0 {
		t.Fatalf("unexpected execution waterfall: %+v", execDetail)
	}

	// 5. Devtools App Graph (/api/observe/graph) & Embedded Observe UI (/observe)
	var graph forest.AppGraph
	ta.Get("/api/observe/graph").Do().ExpectStatus(http.StatusOK).DecodeJSON(&graph)
	if graph.App != "observe-demo" || len(graph.Modules) < 3 || len(graph.Routes) == 0 {
		t.Fatalf("unexpected AppGraph: %+v", graph)
	}
	ta.Get("/observe").Do().ExpectStatus(http.StatusOK).ExpectBodyContains("Forest Observe")

	// 6. HTTP & Go Runtime Prometheus /metrics
	metricsBody := ta.Get("/metrics").Do().ExpectStatus(http.StatusOK).Rec.Body.String()
	for _, want := range []string{
		"forest_http_requests_total",
		"forest_http_errors_total",
		"forest_http_in_flight",
		"forest_http_request_duration_seconds_count",
		"forest_memory_bytes",
		"forest_goroutines",
	} {
		if !strings.Contains(metricsBody, want) {
			t.Fatalf("expected %q in /metrics output:\n%s", want, metricsBody)
		}
	}

	// 7. Built-in Terminus-style readiness health checks (/ready)
	var ready map[string]any
	ta.Get("/ready").Do().ExpectStatus(http.StatusOK).DecodeJSON(&ready)
	rawReady, _ := json.Marshal(ready)
	for _, check := range []string{"memory_heap", "goroutines", "upstream"} {
		if !strings.Contains(string(rawReady), check) {
			t.Fatalf("expected health check %q in /ready: %s", check, string(rawReady))
		}
	}
	_ = context.Background()
}
