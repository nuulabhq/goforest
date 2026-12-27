# Choose an HTTP engine

Serve a bounded JSON API with Forest’s optional fasthttp engine, test its limits and switch back to the standard Go server without changing your routes.

## Run a small API

The default server uses `net/http`. If your application mostly reads and writes small JSON documents over HTTP/1.1, try [fastengine](/reference/fastengine) on a copy of the service. It reads the complete body, runs the same Forest handler pipeline and writes one buffered response. Middleware, guards, validation and request-scoped services still run. The engine answers ordinary requests from its own read buffer and passes anything unusual, such as a chunked upload or an escaped path, to fasthttp. Your handler sees the same request either way, and `c.Request()` still returns a standard `*http.Request`.

In a new Go module, run `go get github.com/nuulabhq/goforest/fastengine@v0.8.0` to install Forest with the optional engine. Save this program as `main.go`.

```go
package main

import (
	"log"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/fastengine"
)

func main() {
	engine := fastengine.New()
	engine.MaxRequestBodySize = 64 << 10
	engine.MaxResponseBodySize = 1 << 20
	engine.HandlerTimeout = 2 * time.Second

	app := forest.New(nil, forest.WithHTTPEngine(engine))
	app.Router().GET("/trails/:id", func(c *forest.Ctx) error {
		return c.OK(map[string]string{"id": c.Param("id")})
	})
	app.Router().POST("/trails", func(c *forest.Ctx) error {
		var in struct {
			Name string `json:"name" validate:"required"`
		}
		if err := c.BindJSONStrict(&in); err != nil {
			return err
		}
		return c.Created(in)
	})
	if err := app.Listen("127.0.0.1:8080"); err != nil {
		log.Fatal(err)
	}
}
```

Run `go mod tidy` and `go run .`. In another terminal, check a path parameter and a validated request.

```bash
curl -i http://127.0.0.1:8080/trails/cedar
curl -i http://127.0.0.1:8080/trails -H 'Content-Type: application/json' -d '{"name":"Cedar Loop"}'
```

Expect HTTP 200 with `{"id":"cedar"}` and HTTP 201 with `{"name":"Cedar Loop"}`. A second JSON value or a missing name returns 400. An upload over 64 KiB returns 413 before the handler runs. The configured limits apply to this listener, including routes registered by modules.

## Pick limits for your workload

The defaults below apply when you call `fastengine.New()`. The example overrides three of them. Negative limits and timeouts fail at server creation.

| Setting | Default | What it controls |
| --- | --- | --- |
| `MaxRequestBodySize` | 4 MiB | Upload limit before middleware. A stricter route limit still runs afterward. |
| `MaxResponseBodySize` | 8 MiB | Buffered output per response. An oversized write returns `ErrResponseTooLarge`, discards partial output and sends 500. |
| `ReadBufferSize` | 16 KiB | Space for the request line and headers. Allow room for cookies and authorization. |
| `WriteBufferSize` | 16 KiB | Buffer for responses that fasthttp sends. |
| `Concurrency` | 4,096 | Simultaneous connections. Excess connections can receive 503. |
| `forest.WithReadTimeout` | 15 s | Time to read the entire request. The standard server applies it to headers only. |
| `IdleTimeout` | 60 s | Wait for another request on a persistent connection. |
| `WriteTimeout` | 30 s | Time to write a response to the socket. |
| `HandlerTimeout` | Disabled | Cooperative request deadline. After expiry, the engine sends 504 when the handler returns. |
| `GCPercent` | 400 | Target heap growth between garbage collections. A negative value leaves the percentage alone. |
| `DisableAutoMemoryLimit` | `false` | Set to `true` to skip [automatic memory limit detection](#manage-garbage-collection) on Linux. |

The three socket timeouts can fire up to one second early, or a sixteenth of the shortest one if that is less. They never fire late.

Pass `c.Context()` to database calls and other downstream operations so they can stop on deadline. A handler that ignores cancellation can keep running. The context is cancelled when the handler finishes or the shutdown budget expires. A client disconnect alone does not promptly cancel a running handler.

Each concurrent request can hold an upload and a response at the same time. Choose limits together, then measure peak memory under load. Set an upstream body limit as well if your proxy buffers requests.

## Manage garbage collection

When `fastengine` starts serving, it checks the Linux memory limit before raising the default heap growth target from 100 to 400. Both settings apply to the whole Go process and stay in effect after the listener shuts down. Forest’s default `net/http` server changes neither setting.

### Check the automatic memory limit

On Linux the engine reads the current cgroup and its visible parents. It uses **90% of the smallest finite hard limit** it finds in `memory.max` (v2) or `memory.limit_in_bytes` (v1). If no limit is readable, the group is unlimited or the process runs outside Linux, the engine leaves Go’s memory limit alone. Restart the process after changing the container limit to pick up the new value.

For a 768 MiB container the automatic target is about 691.2 MiB. Look for both values in bytes in the startup log when Forest applies the setting.

```text
fastengine: Go memory limit set memory_limit_bytes=724775731 cgroup_limit_bytes=805306368
```

[Go’s memory limit](https://go.dev/doc/gc-guide#Memory_limit) is a soft target for memory the runtime manages. The collector can exceed it, especially when most of the heap is still in use. Native allocations, external memory mappings and other processes sharing the container need their own room. The kernel can still kill a process under memory pressure.

### Reserve more headroom

Set `GOMEMLIMIT` at deployment to cover startup work before the listener opens, or to leave more than 10% free. For example, this leaves 168 MiB of a 768 MiB budget outside the Go target.

```bash
GOMEMLIMIT=600MiB ./ranger-api
```

Forest respects an explicit `GOMEMLIMIT`, including `off`, and any finite limit already set with `debug.SetMemoryLimit`. To skip detection in code, set `engine.DisableAutoMemoryLimit = true` before creating the server. This preserves the current runtime limit.

### Tune heap growth independently

A higher percentage lets Go collect less often at the cost of a larger heap. These approximate heap goals ignore roots and assume there is no tighter memory target. As Go approaches its memory limit it can collect sooner.

| Live heap | Heap goal at 100 | At 400 |
| --- | --- | --- |
| 10 MB | About 20 MB | About 50 MB |
| 200 MB | About 400 MB | About 1 GB |

| To | Use |
| --- | --- |
| Set the value at deployment | `GOGC=200`. It overrides `engine.GCPercent`, and `GOGC=100` restores Go’s default. |
| Set the value in code | `engine.GCPercent = 200` |
| Keep automatic memory protection only | `engine.GCPercent = -1` |
| Manage both settings yourself | `engine.GCPercent = -1` and `engine.DisableAutoMemoryLimit = true` |
| Keep a value your application already chose | Call `debug.SetGCPercent` before `Listen`. The engine changes it only if it is still 100 or you set `GCPercent`. |

When the engine sets the default percentage it logs `gc_percent=400`. Run a representative load test with `GODEBUG=gctrace=1` to see each collection and its heap goal. Compare peak container memory and request latency. If the live data alone fills the budget, reduce cache sizes or concurrency, or increase the container limit.

## Keep streaming routes on the standard server

Choose one engine per managed listener. Keep the default for WebSockets, server-sent events, flush-based NDJSON or chunks, large file streams, response trailers, and handlers that rely on disconnect notification. The buffered engine rejects upgrades and Forest’s flush-based stream helpers with 501. It does not automatically switch engines for a particular path. Other writes, including a file copied to the response, count against the response limit.

To switch back, remove `forest.WithHTTPEngine(engine)` and the unused configuration, then restart the service. Go still honors `GOGC` and `GOMEMLIMIT` from the environment. If a separate HTTP server calls `app.ServeHTTP`, that server already owns the transport. For HTTP/2 use an appropriately configured standard Go server or terminate it at a proxy.

## Verify the change

First run the same status, header, cookie and response-body checks against both listeners. A direct `httptest.NewRecorder` call exercises your handler and skips both network servers. Compare throughput, p95 and p99 latency, memory and errors over real connections, with the same concurrency and payloads. Repeat with authentication and storage enabled before rolling out.

[Graceful shutdown](/docs/reliability-standalone/graceful-shutdown) works through `app.ListenContext` and `app.Close`. During a deployment, check that a request already in progress can finish before shared services close.
