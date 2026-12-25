# Investigate an error with Forest Observe

Start a local service, cause one lookup to fail and follow its trace ID from an HTTP response to the recorded operation. Then expose the same collector to an MCP client in memory.

## Run a service with a collector

Save this as `main.go` in an [initialized module](/docs/getting-started/install). Use a dedicated process for this exercise. [observe.Module](/reference/observe#Module) installs its collector as the process-wide recorder by default. The tracing interceptor creates a span around each request. Each custom span takes the handler's context so it joins the same trace.

```go
package main

import (
	"log"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/trace"
)

func main() {
	col := observe.NewCollector(trace.NewMemoryStore(100))
	app := forest.New([]*forest.Module{
		observe.Module(observe.ModuleOptions{Collector: col}),
	})
	app.UseInterceptors(trace.Interceptor())
	app.Router().GET("/report", func(c *forest.Ctx) error {
		_, lookup := trace.Start(c.Context(), trace.KindStep, "report.lookup")
		if c.Query("park") != "cedar" {
			err := forest.NotFound("report unavailable")
			lookup.End(err)
			return err
		}
		lookup.End(nil)
		return c.OK(map[string]string{"park": "cedar"})
	})
	if err := app.Listen("127.0.0.1:8080"); err != nil {
		log.Fatal(err)
	}
}
```

Run `go mod tidy` and `go run .`, then make one successful request and one failing request in a second terminal. Copy the `X-Trace-ID` header from the **404** response.

```bash
curl -i 'http://127.0.0.1:8080/report?park=cedar'
curl -i 'http://127.0.0.1:8080/report?park=pine'
```

## Find the failed lookup

Open the [local dashboard](http://127.0.0.1:8080/observe) or use the HTTP API. Replace the value of `trace_id` with the header you copied.

```bash
base=http://127.0.0.1:8080/api/observe
curl -sS "$base/analytics"
curl -sS -G "$base/operations" --data-urlencode 'name=report.lookup'
trace_id='paste-the-header-value-here'
curl -sS "$base/executions/$trace_id"
```

1. Find `report.lookup` in `operations`. On a fresh server it has two observations and one error. The percentile estimates describe a very small sample.
2. In the operation detail, compare `summary` with `executions`. The latter contains individual runs including the same trace ID you copied. Omitting `name` returns 400. An unknown operation returns 404.
3. In the execution detail, look for `has_error` and the child span named `report.lookup`. Both the HTTP span and the lookup can record the same failure. Counting every failed span as a separate failed request would double-count this incident.

The collector keeps recent executions and a bounded latency window in memory. The operation count can outlive the detailed trace. If execution lookup returns 404, check the serving process, restarts and eviction before concluding that the request never arrived. Use stable operation names such as `report.lookup`. A distinct name for every park or request grows the number of buckets.

## Connect a diagnostic tool

Use [RegisterMCPTools](/reference/observe#RegisterMCPTools) with the **same** collector. A second collector would have no record of the requests. Pass the initialized app to include the module graph, or pass `nil` for the four telemetry tools alone.

```go
package example

import (
	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/observe"
)

func Diagnostics(col *observe.Collector, app *forest.App) *mcp.Server {
	srv := mcp.NewServer("trail-diagnostics", "1.0.0", nil)
	observe.RegisterMCPTools(srv, col, app)
	return srv
}
```

Registration creates tool definitions. To connect an external client, choose an [MCP transport](/docs/ai-workflows-mcp/mcp-transport) and restrict [who can invoke the tools](/docs/ai-workflows-mcp/mcp-permissions). Read-only operations can disclose internal route names, attributes or errors. Keep this demo bound to loopback. Setting `MountUI` to a pointer to `false` removes the dashboard route while the JSON endpoints remain available.

## Verify discovery without a network listener

Save this as `observe_test.go` in an empty subdirectory of the module. Run `go test -v ./...` from the module root. The test checks both sides of the boundary. A failed operation must appear in the collector, and the diagnostic server must advertise trace inspection without the optional app graph.

```go
package example_test

import (
	"errors"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/trace"
)

func TestDiagnostics(t *testing.T) {
	col := observe.NewCollector(nil)
	ctx := trace.WithRecorder(t.Context(), col)
	_, step := trace.Start(ctx, trace.KindStep, "report.lookup")
	step.End(errors.New("report unavailable"))
	detail, ok := col.Execution(step.TraceID)
	if !ok || !detail.HasError {
		t.Fatal("missing failed trace")
	}
	srv := mcp.NewServer("trail-diagnostics", "1.0.0", nil)
	observe.RegisterMCPTools(srv, col, nil)
	client, err := mcp.NewTestClient(ctx, srv)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	list, err := client.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range list {
		names[tool.Name] = true
	}
	if len(names) != 4 || !names["observe_trace"] || names["observe_graph"] {
		t.Fatalf("unexpected tools: %v", names)
	}
}
```
