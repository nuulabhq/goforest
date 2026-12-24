# Observability & Benchmarks

Forest includes built-in distributed tracing, Prometheus metrics, framework-aware 3-zoom APM + Devtools, and readiness health checks — all in pure Go with zero mandatory external agents.

---

## 1. Distributed Tracing (`trace/`)

Package `github.com/nuulabhq/goforest/trace` propagates context-carried span trees across HTTP routes, `httpclient`, `microservice` RPC/events, `orm`, `queue`, `workflow`, `webhook`, `schedule`, and AI/LLM calls using the W3C `traceparent` standard.

### HTTP Tracing, Trace-Correlated Logs & `/api/traces`

```go
package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/trace"
)

func main() {
	// Trace-correlated slog logger: automatically injects trace_id & span_id into every log line
	logger := trace.NewLogger(os.Stdout, true, slog.LevelInfo)
	// Or wrap an existing slog.Handler:
	// logger := slog.New(trace.WrapSlogHandler(slog.NewJSONHandler(os.Stdout, nil)))

	app := forest.New([]*forest.Module{
		// Registers *trace.MemoryStore, sets global recorder, and mounts /api/traces
		trace.Module(),
	},
		forest.WithName("billing-api"),
		forest.WithLogger(logger),
	)

	// Automatically extracts/injects W3C traceparent and records HTTP spans
	app.UseInterceptors(trace.Interceptor())
}
```

### Custom Spans & OTLP Export

Create child spans anywhere with `trace.Start` and stream spans to Jaeger, Grafana Tempo, Honeycomb, or an OpenTelemetry Collector via `trace.NewOTLPExporter`:

```go
// Custom span inside a service
ctx, sp := trace.Start(ctx, trace.KindInternal, "billing.calculateTax",
	trace.WithAttrs(map[string]any{"country": "US", "amount_cents": 4900}),
)
tax, err := calculateTax(ctx)
sp.End(err)

// Export spans via OTLP/HTTP (or OTLP/gRPC with GRPC: true)
if cfg, ok := trace.OTLPConfigFromEnv(); ok {
	exporter, err := trace.NewOTLPExporter(cfg)
	if err == nil {
		trace.SetRecorder(trace.Multi{store, exporter})
		defer exporter.Shutdown(context.Background())
	}
}
```

When `trace.Module()` is mounted (default `MountAPI: true`), query live traces via `GET /api/traces`. Secret headers and sensitive fields are automatically redacted to `[redacted]`.

---

## 2. Prometheus Metrics (`metrics/`)

Package `github.com/nuulabhq/goforest/metrics` provides zero-dependency Prometheus `Counter`, `Gauge`, and `Histogram` types, pre-wired HTTP/Queue/Workflow/Agent/Runtime metrics, and a `/metrics` text exposition endpoint.

```go
m := metrics.NewMetrics()

app := forest.New([]*forest.Module{
	// Mounts GET /metrics (auto-refreshes Go memory & goroutine gauges)
	metrics.Module(m),
})

// Records HTTPRequests, HTTPErrors, HTTPInFlight, and HTTPDuration automatically
app.UseInterceptors(metrics.Interceptor(m))
```

### Custom Business Metrics

```go
ordersTotal := metrics.NewCounter("app_orders_total", "Total orders created")
activeSessions := metrics.NewGauge("app_active_sessions", "Active user sessions")
checkoutLatency := metrics.NewHistogram("app_checkout_duration_seconds", "Checkout duration")

ordersTotal.WithLabels(map[string]string{"plan": "pro"}).Inc()
activeSessions.Set(42)
start := time.Now()
// ...
checkoutLatency.ObserveDuration(start)
```

---

## 3. Forest Observe: 3-Zoom APM & Devtools (`observe/`)

Package `github.com/nuulabhq/goforest/observe` aggregates spans into a framework-aware APM and live architecture explorer with an embedded zero-framework HTML/CSS/JS dashboard at `/observe`.

### The 3 Zoom Levels

| Zoom Level | Endpoint | What It Shows |
| --- | --- | --- |
| **Level 1: Analytics** | `GET /api/observe/analytics` | Throughput, error rate %, and p50 / p95 / p99 latencies per operation |
| **Level 2: Operation** | `GET /api/observe/operations?name=<op>` | Detailed latency distribution, recent executions, and errors for one operation |
| **Level 3: Execution** | `GET /api/observe/executions/:trace_id` | Full span waterfall tree (HTTP -> ORM -> Cache -> Queue -> Workflow -> LLM) |
| **Recent Errors** | `GET /api/observe/errors` | Latest failed executions across all operations |
| **Live App Graph** | `GET /api/observe/graph` | Live `app.Graph()` module, provider, and route dependency topology |
| **Dashboard UI** | `GET /observe` | Embedded vanilla dark-mode APM & App Graph viewer |

```go
app := forest.New([]*forest.Module{
	observe.Module(), // mounts /api/observe/* and /observe UI, installs Collector as trace.Recorder
})
app.UseInterceptors(trace.Interceptor())
```

You can also inspect `app.Graph()` programmatically in tests or admin endpoints to audit every registered module, provider binding, and route path.

---

## 4. Health Checks (`forest.WithHealthChecks` & `observe`)

Forest exposes `GET /health` (liveness) out of the box and supports pluggable readiness indicators on `GET /ready` (returning `503 Service Unavailable` if any indicator fails):

| Indicator | Package | Checks |
| --- | --- | --- |
| `forest.MemoryHealthCheck(maxHeapBytes)` | `forest` | Fails when Go heap `Alloc` exceeds `maxHeapBytes` |
| `forest.GoroutineHealthCheck(maxGoroutines)` | `forest` | Fails when `runtime.NumGoroutine()` exceeds threshold |
| `forest.HTTPPingHealthCheck(name, url, timeout...)` | `forest` | Fails if upstream HTTP endpoint does not return 2xx/3xx |
| `observe.ORMHealthCheck(name, engine)` | `observe` | Pings the ORM SQL connection pool |
| `observe.RedisHealthCheck(name, rdb)` | `observe` | Pings Redis/Dragonfly |
| `forest.HealthCheck(name, fn)` | `forest` | Custom readiness check function |

```go
app := forest.New(modules,
	forest.WithHealthChecks(
		forest.MemoryHealthCheck(512<<20), // 512 MB heap limit
		forest.GoroutineHealthCheck(5000),
		forest.HTTPPingHealthCheck("payments", "https://payments.internal/health", 2*time.Second),
		observe.ORMHealthCheck("primary-db", ormEngine),
		observe.RedisHealthCheck("redis", redisClient),
	),
)
```

---

## 5. Verified Benchmarks (Apple M5 Max)

All benchmarks below were measured on **Apple M5 Max** running Forest `v0.1.0` across real end-to-end applications (`examples/timberdesk`, `examples/timberops`, and the 20 domain apps) with full middleware, DI, validation, ORM/GraphQL/Microservice stacks, and tracing active:

| Workload | Example App / Stack | Latency / Throughput | Notes |
| --- | --- | --- | --- |
| **Health JSON** | `timberdesk` (`GET /health`) | **5.31 µs/op** | Full middleware pipeline + JSON encoding |
| **Cached Auth GET** | `timberdesk` (JWT + `CacheInterceptor`) | **25.6 µs/op** | Authenticated GET served from Forest cache |
| **TCP Microservice RPC** | `timberops` (`microservice` multiplexed TCP) | **30.6 µs/op** | End-to-end typed Request–Response RPC over TCP |
| **4-Step AI Workflow** | `timberops` (`workflow` + RAG + AI) | **86.8 µs/op** | Durable multi-step workflow with persistence & state |
| **SQLite List + Preload** | `timberdesk` (`orm` `Preload` relations) | **102 µs/op** | Pure-Go SQLite query with eager relation preloading |
| **Concurrent GraphQL DataLoader** | `timberdesk` (`graphql` + `UseDataLoader`) | **395 µs/op** | Concurrent field resolution with batched DataLoader |
| **Live-TCP LoadTest** | `e2e.Suite.LoadTest` over real sockets | **4,063 RPS** | **0% errors** under concurrent live-TCP traffic |

### Reproducing Benchmarks Locally

Run the flagship benchmarks via the root `Makefile`:

```bash
make bench
# Equivalent to:
cd examples && go test -run=^$ -bench=. -benchmem -benchtime=1s ./timberdesk/... ./timberops/...
```

Or benchmark all 23 example applications:

```bash
cd examples && go test -run=^$ -bench=. -benchmem ./...
```

---

**Previous**: [Testing & Live-TCP E2E](11-testing-e2e.md) · **Next**: [CLI & Deployment](13-cli-deployment.md)
