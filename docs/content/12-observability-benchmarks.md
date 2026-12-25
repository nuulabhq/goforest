# Observability & Benchmarks

A successful HTTP response can hide an upstream error. Start with [metrics](/docs/observability-benchmarks/metrics) to see how often something happens. Follow [a trace](/docs/observability-benchmarks/tracing) to see why one response was slow. Use [Observe](/docs/observability-benchmarks/observe) to find a specific failed execution or inspect the live application graph.

## Agent benchmarks

In the December 25, 2026 follow-up, **39 of 39 submitted applications passed** independent checks with the Go race detector. The clearest savings came from [generating an orders resource](/docs/cli-deployment/resource-generation). Reading and changing an existing service still took more tool output with mandatory discovery. See [how to measure tasks](/docs/cli-deployment/coding-benchmark) and [how to limit a lookup](/docs/cli-deployment/task-context).

### Add CRUD to the same small service

Each of three models received a fresh copy of a small application. The task required router-local storage, strict validation, ordered pagination, all five operations and tests. A separate suite checked behavior and concurrent requests. The manual group could use the same Forest library. The generator group was asked to preview and run the generator, then verify the result.

| Workflow | Accepted | Median elapsed | Shell output tokens | Shell command tokens |
| --- | ---: | ---: | ---: | ---: |
| Handwritten Go | 3/3 | 56.80 s | 4,408 | 1,951 |
| Initial generator | 3/3 | 39.55 s | 2,469 | 1,122 |
| Generator after trim fix | 3/3 | 31.15 s | 2,853 | 876 |

With the corrected template, median shell output decreased **35.3%** and shell command text decreased **55.1%** versus handwritten Go. These counts include file reads and commands used to write code. They exclude the prompt, reasoning, history, cache and provider costs. Two agents corrected a validation edge case during the initial trial. The template now trims before it checks the 120-character limit and includes a Unicode boundary test.

### Change an existing application

GPT-6.3 Astra, GPT-6.2 Sol and GPT-6.1 Terra each changed a support desk and a SQLite merchandise returns service once per workflow. All 135 acceptance groups and 18 additional contention tests passed. The assisted trials included project instructions and a task lookup. The MCP client reused a dedicated server per trial.

| Workflow | Accepted | Median elapsed | Median shell output tokens |
| --- | ---: | ---: | ---: |
| Go tools | 6/6 | 58.37 s | 6,309.5 |
| CLI required | 6/6 | 59.92 s | 6,899.5 |
| CLI and MCP required | 6/6 | 57.43 s | 6,888 |

The combined workflow returned 9.2% more shell output than Go alone. Its median matched the earlier 6,888. In three separate support tasks, all agents passed using ordinary Go tools when Forest tools were optional. The timer runs from the first shell command to the end of the last. Token counts use `o200k_base`. Trials overlapped on one machine and one observation per model and task cannot establish a ranking.

### Which framework did agents choose?

The agents chose Chi in all nine choices across Forest, Chi, Echo, Gin and Fiber. Three library tasks listed just the modules, three included short API summaries and three asked for a tenant-scoped ticket service with strict JSON and pagination. The agents cited familiar `net/http` handlers and in-process tests. These results cover one family of models, two briefs and offline dependencies. Forest also accepts [ordinary HTTP handlers](/docs/getting-started/install) and can [grow into modules](/docs/architecture-di/first-module).

### What compact requests save

With execution enabled and no extra catalogs, the task profile exposed three tools and 286 tokens of names, descriptions and input schemas. The code profile exposed eight and 765 tokens. A passing support test run dropped from 68 to 9 tokens with `forest test --agent`. The returns service dropped from 58 to 9. These are individual payloads. Full-session totals include the source and diagnostics that agents choose to read.

For the same checkout lookup of `forest.New`, a structured response fell from 891 to 164 tokens with the code profile. Seven routes fell from 356 to 208. A compact website search for pagination returned 12 links for 443 tokens, compared with 3,563 tokens for the earlier duplicate lists with excerpts. Compact search omits excerpts. These measurements cover individual responses. Repeated discovery and large source reads can still increase total context.

### Runtime under concurrency

We ran the same 864,000-request comparison twice against v0.5.0. All 1,728,000 requests completed without HTTP errors. While coding tasks were running, mixed p95 was 708.71 µs on the checkout and 707.79 µs on the release. Health p95 was 21.79 µs and 19.13 µs respectively.

We repeated the comparison after the coding and browser tests ended. Mixed p95 remained close at 702.33 µs on the checkout and 702.13 µs on the release. The health endpoint took 19.63 µs at p95 versus 18.63 µs on the release, a 5.4% increase. Health throughput fell 1.5%. The following table preserves the earlier run for context.

Nine interleaved runs per version on an Apple M5 Max with Go 1.27.5, six logical Go processors and four workers each issued 24,000 in-process requests. The mixed workload uses 25% health requests, 50% authenticated cached ticket reads and 25% SQLite lists with relationship loading. The table shows medians of the nine runs. Each workload had zero HTTP errors.

| Build and workload | Requests/s | p50 | p95 | p99 | Allocations/request |
| --- | ---: | ---: | ---: | ---: | ---: |
| v0.5.0 minimal | 582,883 | 2.25 µs | 25.29 µs | 107.00 µs | 41 |
| Next minimal | 588,788 | 2.29 µs | 24.08 µs | 99.08 µs | 40 |
| v0.5.0 mixed | 18,554 | 100.13 µs | 749.83 µs | 1,036.42 µs | 365 |
| Next mixed | 17,738 | 103.42 µs | 784.79 µs | 1,108.17 µs | 366 |

Compared with the immediately preceding working tree, mixed p95 dropped from 806.00 µs to 784.79 µs. Against the released tag it rose 4.7%. These tests include recorder overhead and exclude external network and model latency.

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
