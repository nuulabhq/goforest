# HTTP and queue metrics

Count successful and failed trail requests, expose their duration as a histogram and check the exported data without running a monitoring service.

## Start with one registry

A ranger reports that the map takes a long time to open. First check how many requests reached the map route, how many returned errors and how many are still running. If a route enqueues background work, check the queue separately. An accepted HTTP response can hide a growing backlog.

[metrics.NewMetrics](/reference/metrics#NewMetrics) creates a registry containing HTTP, job and runtime measurements. Share one instance between the code recording observations and the endpoint exporting them. A collector reads cumulative values. Keep the registry alive across requests so subsequent readings describe the same process.

## Instrument the route you want to count

Add the metrics module to the same application as your handler. Attach the interceptor to the route so the collector's own requests stay out of the totals.

```go
package example

import (
	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/metrics"
)

func MapService() *forest.App {
	registry := metrics.NewMetrics()
	app := forest.New([]*forest.Module{metrics.Module(registry)})
	app.Router().GET("/trails", func(c *forest.Ctx) error {
		if c.Query("park") == "" {
			return forest.BadRequest("park required")
		}
		return c.OK([]string{"Cedar Loop"})
	}).Interceptors(metrics.Interceptor(registry))
	return app
}
```

Run `MapService().Listen("127.0.0.1:8080")` from your entry point. On a fresh process, make two requests and inspect the export.

```bash
curl -i 'http://127.0.0.1:8080/trails?park=cedar'
curl -i http://127.0.0.1:8080/trails
curl -sS http://127.0.0.1:8080/metrics | grep '^forest_http_'
```

Look for two requests, one error and two duration observations. Now issue one more request with a park. The error count stays at one while the total increases to three. On a running service compare changes over the same interval, accounting for counter resets when the process restarts.

## Verify the exported series

Put this test in `metrics_test.go` and run `go test -run '^TestTrailMetrics$' -v`. It instruments a single route. Fetching the metrics endpoint leaves the route counts unchanged, which makes it easy to inspect two precise observations.

```go
package example_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/metrics"
)

func TestTrailMetrics(t *testing.T) {
	m := metrics.NewMetrics()
	trails := forest.NewModule("trails").Controllers(
		forest.ControllerFunc(func(r *forest.Router) {
			r.GET("/trails", func(c *forest.Ctx) error {
				if c.Request().URL.Query().Get("park") == "" {
					return forest.BadRequest("park required")
				}
				return c.OK("Cedar Loop")
			}).Interceptors(metrics.Interceptor(m))
		}),
	)
	app := forest.New([]*forest.Module{trails, metrics.Module(m)})
	ctx := context.Background()
	if err := app.Init(ctx); err != nil {
		t.Fatal(err)
	}
	defer app.Close(ctx)
	get := func(path string, status int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != status {
			t.Fatalf("%s returned %d, body %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	get("/trails?park=cedar", 200)
	get("/trails", 400)
	body := get("/metrics", 200)
	for _, line := range []string{
		"forest_http_requests_total 2",
		"forest_http_errors_total 1",
		"forest_http_in_flight 0",
		"forest_http_request_duration_seconds_count 2",
	} {
		if !strings.Contains(body, line+"\n") {
			t.Fatalf("missing %q in %s", line, body)
		}
	}
}
```

The 400 response counts toward both requests and errors. Both requests finished before the read, so the in-flight gauge has returned to zero. A request to an unknown URL might never reach this route interceptor. Use an intentional handler error when checking that the failure path is wired.

## Interpret a reading

| Measurement | Update | Useful comparison |
| --- | --- | --- |
| `HTTPRequests` and `HTTPErrors` | Counters increase after the handler returns | Divide the increase in errors by the increase in requests over the same interval, when requests increased. |
| `HTTPInFlight` | Gauge rises on entry and falls on exit | Compare sustained concurrency with latency and request volume. |
| `HTTPDuration` | Histogram observes elapsed seconds | Divide the change in `_sum` by the change in `_count` to get mean duration for the interval. |
| `QueueDepth` and `WorkersActive` | Gauges set by application or worker instrumentation | Growing depth while workers stay occupied can indicate a bottleneck. |

The histogram exports cumulative buckets. An observation of 0.2 seconds belongs to the 0.25-second bucket and every larger one. To find how many calls stayed within 250 ms, divide the increase in that bucket by the increase in the total count. Adding the bucket counts together would count a fast request repeatedly. Account for counter resets when an instance restarts.

## Include the rest of the application

Call [App.UseInterceptors](/reference/forest#App.UseInterceptors) with `metrics.Interceptor(m)` before initialization to extend coverage. Remove the per-route interceptor when switching to global coverage, or the same handler can record each request twice. Global instrumentation can include the scrape itself. A scrape may therefore see an active request even when there are no visitors.

[metrics.Module](/reference/metrics#Module) mounts `/metrics` outside the global route prefix. Pass a second argument to select another path. [Metrics.Handler](/reference/metrics#Metrics.Handler) refreshes uptime, heap allocation and goroutine gauges when read. Make the endpoint available to the intended monitoring service and check its actual path when configuring access.

## Diagnose missing observations

If every value stays at zero, check instance identity. `metrics.Module(nil)` creates a new registry, while `metrics.Interceptor(nil)` and helpers such as `metrics.JobEnqueued()` use `metrics.DefaultMetrics`. Pass the same explicit registry everywhere or use the shared default consistently. For a separate job registry, increment its fields directly and record durations with [ObserveDuration](/reference/metrics#Histogram.ObserveDuration).

Use the [URL shortener](/examples/06_url_shortener) to see metrics alongside [request traces](/docs/observability-benchmarks/tracing). Run the repository’s export and concurrency tests to verify the underlying counter and histogram behavior.

```bash
go test -count=1 -v ./metrics -run '^TestMetrics_(FormatAndHandler|Concurrent)$'
```
