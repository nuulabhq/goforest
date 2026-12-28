# Benchmark a Forest route

Measure the cost of serving a real JSON route, verify what each iteration returns and compare two implementations with the same workload.

## Define the question before measuring

Suppose you are considering a new response format for the park map. How much CPU time and allocation does a request take through Forest’s router and JSON writer? A useful benchmark needs the same route, payload, setup and request lifecycle on both sides of the change.

Here the measured operation includes creating a request, creating a response recorder, matching a route, executing the handler and writing its response. Startup runs once. The test exercises [App.ServeHTTP](/reference/forest#App.ServeHTTP) in process, which leaves out connection management, the network and a browser’s rendering work. For that broader question, collect request distributions from a representative deployment as well.

## Isolate the operation under measurement

Start with a small application so a database, cache or remote dependency cannot dominate your measurement. This is the handler whose cost the benchmark below isolates.

```go
package example

import "github.com/nuulabhq/goforest"

type TrailSummary struct {
	Name string `json:"name"`
	Open bool   `json:"open"`
}

func Register(r *forest.Router) {
	r.GET("/trails/cedar", func(c *forest.Ctx) error {
		return c.OK(TrailSummary{Name: "Cedar", Open: true})
	})
}
```

For a second implementation, change only the response construction. Keep the response status, fields, recorder and routing path identical.

```go
return c.OK(map[string]any{"name": "Cedar", "open": true})
```

If the map variant allocates more often, inspect the cost per operation before changing the application. A measurable allocation difference on a static route can vanish into the variance of a database-backed endpoint.

## Pair correctness with measurement

Save this as `route_test.go` in a package using Forest. Run `go test -run '^TestTrailRoute$' -v` first. The correctness test checks the decoded response. The benchmark checks status on every iteration so accidentally timing a fast 404 cannot look like an improvement.

```go
package example_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nuulabhq/goforest"
)

type trailSummary struct {
	Name string `json:"name"`
	Open bool   `json:"open"`
}

func trailRouter(tb testing.TB) *forest.App {
	tb.Helper()
	mod := forest.NewModule("trails").Controllers(
		forest.ControllerFunc(func(r *forest.Router) {
			r.GET("/trails/cedar", func(c *forest.Ctx) error {
				return c.JSON(http.StatusOK, trailSummary{Name: "Cedar", Open: true})
			})
		}),
	)
	app := forest.New([]*forest.Module{mod})
	if err := app.Init(context.Background()); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if err := app.Close(context.Background()); err != nil {
			tb.Error(err)
		}
	})
	return app
}

func TestTrailRoute(t *testing.T) {
	app := trailRouter(t)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/trails/cedar", nil))
	var got trailSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if rec.Code != 200 || got.Name != "Cedar" || !got.Open {
		t.Fatalf("status=%d result=%+v", rec.Code, got)
	}
}

func BenchmarkTrailRoute(b *testing.B) {
	app := trailRouter(b)
	b.ReportAllocs()
	for b.Loop() {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/trails/cedar", nil)
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status %d, body %s", rec.Code, rec.Body.String())
		}
	}
}
```

The handler returns `{"name":"Cedar","open":true}` through [Ctx.JSON](/reference/forest#Ctx.JSON). All work before the first `b.Loop()` call stays outside the timed loop. Each iteration gets a new request and recorder. Reusing a recorder can let a previous status code leak into later checks, and a growing body buffer can skew memory use.

## Capture repeatable samples

Run these commands in the directory containing the test. Keep the same Go version, CPU settings and background workload across both runs. Record the revision and whether instrumentation was enabled alongside the results.

```bash
go version
go env GOOS GOARCH
go test -run '^$' -bench '^BenchmarkTrailRoute$' -benchmem -count=5 > before.txt
```

Change one variable, such as how you construct the response. Rerun the correctness test and capture another set of samples.

```bash
go test -run '^TestTrailRoute$' -v
go test -run '^$' -bench '^BenchmarkTrailRoute$' -benchmem -count=5 > after.txt
```

The `-run '^$'` filter skips regular tests during measurement. If both files contain only a package success line, check the benchmark name, the `_test.go` suffix and the directory. An installed `benchstat` command can compare the two files with `benchstat before.txt after.txt`.

## Verify optimized behavior

In the Forest checkout, run the reference checks when changing a route matcher, the buffered HTTP engine or JSON decoding.

```bash
make verify-fast-paths FUZZTIME=30s
```

The duration applies to each of four Go fuzz targets. Routing compares handler selection and allowed methods against a segment-by-segment walk. Request tests compare the parsed method, target, host and body with established HTTP parsers, then reuse the input buffer. Response tests split a payload across writes and check the result against the body limit. JSON tests compare decoding with Go's standard library.

Go can save a minimized failing input under the package's `testdata/fuzz` directory. Keep the regression case with the fix. Ordinary `go test` runs replay seeds. Fuzzing samples possible inputs and cannot establish formal equivalence.

## Measure tail latency

Run the same request mix against a real listener. Capture raw round-trip times from immediately before writing a request through the last response byte. At a fixed arrival rate, record the delay between the scheduled send and the actual write separately. A busy load generator can otherwise make a fast server look slow.

Compare p50, p95, p99 and p99.9 at the same offered load. Then test saturation separately. Some tools adjust latency histograms to estimate requests a blocked client could have sent. Label adjusted values and compare them only with results from the same method. Keep errors, timeouts, throughput and memory alongside each latency sample.

## Read the result

| Column | Meaning | Common misreading |
| --- | --- | --- |
| Iterations | Number of times the operation ran in the measurement | A longer run can have more iterations even when the route is slower. |
| `ns/op` | Average elapsed nanoseconds per operation | This is an average. It cannot establish a 99th-percentile latency. |
| `B/op` | Average allocated bytes per operation | Allocated bytes differ from memory still live after collection. |
| `allocs/op` | Average allocations per operation | Lower allocations can help even if the byte total remains similar. |

Compare the spread within each set before interpreting a small change between them. Run longer or collect more samples when the sets overlap substantially. If you want to isolate JSON serialization, create a second benchmark that only serializes the payload. Keep the full route benchmark to check whether a serialization improvement reaches the application.

## Compare with a repository workload

Start with the root application tests. Then enter the separate examples module to run [TimberDesk’s health route and cached ticket benchmarks](/examples/timberdesk). The short command below checks that the fixtures work. Increase the run time and repeat count for performance comparisons.

```bash
go test -count=1 -v . -run '^Test(AppModulesDIValidationAndOpenAPI|PipelineOrderAndProviderOverride)$'
cd examples
go test ./timberdesk -run '^$' -bench '^BenchmarkTimberDesk(HealthJSON|AuthCachedTicketGET)$' -benchmem -benchtime=10x
```

The ticket benchmark creates a tenant and seeds tickets before measurement, then warms the cache. It answers a different question from a first read against SQLite. Keep cold and warm cases separate, and use [request traces](/docs/observability-benchmarks/tracing) to check whether the expected database and [cache](/docs/batteries-ecosystem/cache) paths ran.
