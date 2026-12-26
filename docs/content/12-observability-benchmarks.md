# Observability & Benchmarks

A successful HTTP response can hide an upstream error. Start with [metrics](/docs/observability-benchmarks/metrics) to see how often something happens. Follow [a trace](/docs/observability-benchmarks/tracing) to see why one response was slow. Use [Observe](/docs/observability-benchmarks/observe) to find a specific failed execution or inspect the live application graph.

## Agent benchmarks

All 54 submissions in the December 25, 2026 discovery study passed independent tests under the Go race detector. Thirty tasks assigned Forest. In 24 open choices, agents chose Chi 23 times and Forest once. The biggest measured savings came from [generating an orders resource](/docs/cli-deployment/resource-generation).

The trial records, [grading method](/docs/cli-deployment/coding-benchmark) and measurements are available in this checkout. Open `docs/benchmarks/2026-12-25-discovery.md` for the full report, the adjacent JSON file for individual grades or the HTML file for an interactive comparison.

### Add CRUD to the same small service

Each of three models received a fresh copy of a small application. The task required router-local storage, strict validation, ordered pagination, all five operations and tests. A separate suite checked behavior and concurrent requests. The manual group could use the same Forest library. The generator group was asked to preview and run the generator, then verify the result.

| Workflow | Accepted | Elapsed | Command tokens | Output tokens | Combined tokens |
| --- | ---: | ---: | ---: | ---: | ---: |
| By hand | 3/3 | 60.78 s | 2,166 | 2,250 | 4,548 |
| Generate and verify | 3/3 | 15.12 s | 228 | 2,397 | 2,625 |

The generator reduced median command text by **89.5%**. Output rose 6.5% and combined shell text fell **42.3%**. Commands include inline code. Each column shows the median of the per-submission values, so the two component medians may not add up to the combined median.

**What happened on the next feature?** Three more agents started with the same generated service containing 600 additional Go files. They added a search filter before pagination and fixed a SQLite index rebuild that lost data on failure. All three followed a context cursor beyond the first scan and passed checks for CRUD, filtering, rollback and retry. Median elapsed time was 44.36 seconds.

### Change an existing application

GPT-6.3 Astra, GPT-6.2 Sol and GPT-6.1 Terra each changed a support desk and a SQLite merchandise returns service once per workflow. All 135 acceptance groups and 18 contention tests passed. The assisted trials used the checkout CLI for brief discovery, followed by verification through the CLI or MCP.

| Workflow | Accepted | Elapsed | Combined shell tokens |
| --- | ---: | ---: | ---: |
| Go tools | 6/6 | 47.81 s | 8,288 |
| CLI required | 6/6 | 52.93 s | 7,988 |
| CLI and MCP required | 6/6 | 49.73 s | 8,340.5 |

CLI use reduced median combined shell text by 3.6% compared with Go tools. Requiring both interfaces increased it by 0.6%. In three more support tasks with optional tooling, one agent used the CLI and none used MCP. All three passed.

The counts use `o200k_base` on commands and returned text. Provider totals, reasoning and billing were unavailable. The elapsed interval runs from the first command to the last response. Sessions overlapped on one machine. One observation per model and condition cannot establish a speed ranking.

### Which framework did agents choose?

The candidates were Chi, Echo, Fiber, Forest and Gin. Agents chose Chi in all nine original library and tenant-service tasks, and again in three library tasks with runnable starters. For the same orders API, agents then chose under four different conditions.

| Materials for the orders task | Chi | Forest |
| --- | ---: | ---: |
| Module manifests alone | 3 | 0 |
| Runnable starters and guides, implemented by hand | 3 | 0 |
| Required starter guides, generator available | 2 | 1 |
| Optional starter guides, generator available | 3 | 0 |

The agent that chose Forest used the generator. In the last group, two agents opened every guide and one opened none. The trials used short local guides and cached dependencies, with the Forest CLI as the only installed resource generator in the last two conditions. The results do not measure adoption outside these tasks.

### What compact requests save

Use the generator for a new resource that fits the template. For a known file, start there and test that package. If you need source locations, a single [brief context lookup](/docs/cli-deployment/task-context) returns file names, line ranges and symbols. It includes a cursor when more matches remain.

The same twelve locations in the support service took 433 tokens in the full response and 216 with `--brief`. In the returns service the counts were 376 and 198. Brief results omit the role and signal fields. The task MCP profile with test permission exposed three tools in 301 schema tokens. The code profile exposed eight in 780. A passing test summary used nine tokens on either service.

A budgeted `StrictJSON` signature took 133 tokens. The full example took 1,169. Ask for the signature to check arguments or return values. Request the example when you need to see the surrounding handler and its tests.

### Runtime under concurrency

All **2,592,000 requests** across two runs returned HTTP 200. We rotated the order of three builds across nine rounds on an Apple M5 Max with Go 1.27.5, six Go processors and four workers. Each build served 24,000 in-process requests per workload per round. The mixed workload uses 25% health requests, 50% authenticated ticket reads and 25% SQLite lists with relationship loading. Each cell reports the median of nine rounds from the first run.

| Build and workload | Requests/s | p50 | p95 | p99 | Allocations/request |
| --- | ---: | ---: | ---: | ---: | ---: |
| v0.5.0 minimal | 715,419 | 2.000 µs | 19.209 µs | 85.125 µs | 41 |
| v0.6.1 minimal | 718,105 | 2.083 µs | 18.959 µs | 82.333 µs | 40 |
| Checkout minimal | 708,038 | 2.084 µs | 20.375 µs | 84.084 µs | 40 |
| v0.5.0 mixed | 19,663 | 96.584 µs | 704.583 µs | 911.125 µs | 365 |
| v0.6.1 mixed | 19,587 | 97.417 µs | 703.375 µs | 916.042 µs | 366 |
| Checkout mixed | 19,663 | 97.625 µs | 702.083 µs | 908.167 µs | 368 |

In the repeat run the checkout served 19,626 mixed requests/s against 19,570 on v0.6.1. Mixed throughput was within 0.4% in both runs, with two extra allocations per request. The checkout served 1.4% and 1.9% fewer minimal requests per second, with health p95 about 1.4 µs higher each time. The tests include recorder overhead and exclude network and model latency. They cannot isolate which checkout changes caused the difference. Run the checkout workload from the repository root.

```bash
cd examples
GOMAXPROCS=6 go test -run '^$' -bench ForestLatency -benchmem -benchtime=24000x -count=9 ./timberdesk
```

---

## 1. Distributed Tracing (`trace/`)

[Trace a request across application boundaries](/docs/observability-benchmarks/tracing).

Package `github.com/nuulabhq/goforest/trace` propagates context-carried span trees across HTTP routes, `httpclient`, `microservice` RPC/events, `orm`, `queue`, `workflow`, `webhook`, `schedule`, and AI/LLM calls using the W3C `traceparent` standard.

### HTTP Tracing, Trace-Correlated Logs & `/api/traces`

```go
package main

import (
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
	if err := app.Listen("127.0.0.1:8080"); err != nil {
		logger.Error("server stopped", "error", err)
		os.Exit(1)
	}
}
```

Run `go run .` and open `http://127.0.0.1:8080/api/traces` to inspect the local trace store.

### Custom Spans & OTLP Export

Create a child span with the context passed to your service. End the span with the actual error so failures appear in searches.

```go
// Custom span inside a service
ctx, sp := trace.Start(ctx, trace.KindInternal, "billing.calculateTax",
	trace.WithAttrs(map[string]any{"country": "US", "amount_cents": 4900}),
)
tax, err := calculateTax(ctx)
sp.End(err)
```

To send the same spans to an OpenTelemetry collector and retain a local copy, install one recorder at startup. Explicitly disable the module’s own global registration. Otherwise its initialization can replace the combined recorder. Call this function once from a process that owns the recorder.

```go
package example

import (
	"context"
	"errors"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/trace"
)

func ServeWithExport(cfg trace.OTLPConfig) error {
	exporter, err := trace.NewOTLPExporter(cfg)
	if err != nil {
		return err
	}
	store := trace.NewMemoryStore(1000)
	trace.SetRecorder(trace.Multi{store, exporter})
	app := forest.New([]*forest.Module{
		trace.Module(trace.ModuleOptions{Store: store, MountAPI: true, SetGlobal: false}),
	})
	app.UseInterceptors(trace.Interceptor())
	serveErr := app.Listen("127.0.0.1:8080")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return errors.Join(serveErr, exporter.Shutdown(ctx))
}
```

Use `trace.OTLPConfigFromEnv()` at the call site and check its boolean result before starting an exporter. The bounded shutdown gives queued spans time to leave the process.

When `trace.Module()` is mounted (default `MountAPI: true`), query live traces via `GET /api/traces`. Restrict access to that endpoint. Keep credentials and private values out of span names, attributes, events and errors. Verify the actual recorded payload before enabling exports.

---

## 2. Prometheus Metrics (`metrics/`)

[Record and inspect a metric](/docs/observability-benchmarks/metrics).

Create a single registry and pass it to both the interceptor and the metrics module. A global interceptor measures all matching requests, including instrumentation endpoints. The [route example](/docs/observability-benchmarks/metrics) limits observation to a single operation.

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

Each `WithLabels` call creates a separate counter. Keep the returned handle for the lifetime of the series. These standalone values are independent of the registry exported at `/metrics`. Read them with `Value()`, `Count()` or `Sum()` and publish them through your own collector.

```go
ordersTotal := metrics.NewCounter("app_orders_total", "Total orders created")
activeSessions := metrics.NewGauge("app_active_sessions", "Active user sessions")
checkoutLatency := metrics.NewHistogram("app_checkout_duration_seconds", "Checkout duration")

proOrders := ordersTotal.WithLabels(map[string]string{"plan": "pro"})
proOrders.Inc()
activeSessions.Set(42)
start := time.Now()
// ...
checkoutLatency.ObserveDuration(start)
```

---

## 3. Forest Observe: 3-Zoom APM & Devtools (`observe/`)

[Investigate a failed report lookup](/docs/observability-benchmarks/observe) using the dashboard, HTTP endpoints and MCP tools. Use one collector so the same trace ID appears in each view.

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

[Reproduce a benchmark](/docs/observability-benchmarks/benchmarks) on your own hardware before comparing results.

These historical figures were reported for **Forest v0.1.0** on an Apple M5 Max. Each row measures a different workload. The values describe that run only. To evaluate your current release, capture the Go version, CPU, fixture size, cache state and concurrency alongside the samples.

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

To run every benchmark in the examples module, use the following command.

```bash
cd examples && go test -run=^$ -bench=. -benchmem ./...
```
