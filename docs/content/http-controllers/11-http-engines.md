# Choose an HTTP engine

Choose between the standard Go server and the optional fast engine, run both in one application and verify which one handles each listener.

## Run a small API

The default HTTP mode is `auto`. Without a buffered engine, Forest uses `net/http`. If your application mostly reads and writes small JSON documents over HTTP/1.1, try [fastengine](/reference/fastengine) on a copy of the service. It reads the complete body, runs the same Forest handler pipeline and writes one buffered response. Middleware, guards, validation and request-scoped services still run. The engine answers ordinary requests from its own read buffer and passes anything unusual, such as a chunked upload or an escaped path, to fasthttp. Your handler sees the same request either way, and `c.Request()` still returns a standard `*http.Request`.

Use **Forest v0.9.0 or later** for the optional engine. It fixes how the server finds the next request when a pipelined upload arrives in several parts. On v0.8.0, keep the default server until you upgrade. Create a module and save the program below as `main.go`.

```bash
mkdir ranger-api && cd ranger-api
go mod init example.com/ranger-api
go get github.com/nuulabhq/goforest@v0.9.0
```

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

## Choose automatically or override the engine

In Forest v0.9.0, add `.Buffered()` to each route whose entire pipeline works with a bounded request and response. Include middleware, guards, filters and any library the route calls in that decision. Replace the app construction above with these lines and import `os`.

```go
mode := forest.HTTPMode(os.Getenv("FOREST_HTTP_MODE"))
app := forest.New(nil, forest.WithHTTPMode(mode, engine))
```

For example, a small read can declare its requirements at registration.

```go
app.Router().GET("/trails/:id", func(c *forest.Ctx) error {
	return c.OK(map[string]string{"id": c.Param("id")})
}).Buffered()
```

| Value your program passes to `WithHTTPMode` | What happens at startup |
| --- | --- |
| `auto` or empty | Forest uses the supplied engine for a compatible HTTP/1.1 listener when every available route and fallback is marked. Otherwise it chooses `net/http`. |
| `default` | Force the standard Go server. |
| `fast` | Force the supplied engine even for unmarked routes. A missing engine or incompatible server options cause a startup error. |

An unknown value fails startup. Forest reads no environment variable on its own. With neither option, `auto` selects `net/http` because no buffered engine is linked to the app. An existing `WithHTTPEngine(engine)` call pins that engine. If you supply both options, the last one wins.

**Auto checks compatibility at startup.** Forest can see a declared route contract, TLS settings and server hooks. It cannot predict whether the handler will wait for a database, write a stream or be faster with a particular driver. TLS, h2c, standard-only settings and unmarked routes keep auto on the standard server. Built-in health and readiness routes are marked. The OpenAPI endpoints and ordinary Go handlers start unmarked.

The listener owns parsing, connection reuse and writes. Forest never retries a handler on a different engine. A client could otherwise create an order twice. If the service must enforce an upload limit on both engines, use `forest.BodyLimit` in the route pipeline and configure the proxy. The engine's upload cap, queue limit and handler timeout only apply when that engine is running.

## Use both engines in one process

Replace `main.go` with the following program. It serves the full application on port 8080. The second listener on port 8081 exposes only the routes marked `.Buffered()`. Both listeners share providers, guards and shutdown hooks.

```go
package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/fastengine"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	mode := forest.HTTPMode(os.Getenv("FOREST_HTTP_MODE"))
	profile := forest.PerformanceProfile(os.Getenv("FOREST_PROFILE"))
	app := forest.New(nil,
		forest.WithHTTPMode(mode, fastengine.New()),
		forest.WithPerformance(forest.PerformanceConfig{Profile: profile}),
	)
	app.Router().GET("/trails/:id", func(c *forest.Ctx) error {
		return c.OK(map[string]string{"id": c.Param("id")})
	}).Buffered()
	app.Router().GET("/events", func(c *forest.Ctx) error {
		stream, err := c.SSE()
		if err != nil {
			return err
		}
		return stream.SendEvent(forest.SSEEvent{Data: "ready"})
	})

	err := app.ServeListeners(ctx,
		forest.ListenerConfig{Name: "web", Addr: "127.0.0.1:8080", Mode: forest.HTTPDefault},
		forest.ListenerConfig{Name: "api", Addr: "127.0.0.1:8081", BufferedOnly: true},
	)
	if err != nil {
		log.Fatal(err)
	}
}
```

```bash
FOREST_HTTP_MODE=auto FOREST_PROFILE=auto go run .
# In another terminal
curl -i http://127.0.0.1:8081/trails/cedar
curl -N http://127.0.0.1:8080/events
curl -i http://127.0.0.1:8081/events
```

Both variables can be omitted to keep `auto`. Expect JSON with status 200, a single `data: ready` event, then a 404. Stop and restart with `FOREST_HTTP_MODE=default go run .` to move the API back to the standard server. Its route restriction stays in effect. With `fast`, only the API switches because the web listener explicitly requests `HTTPDefault`.

For one public URL, route `/trails/` at the reverse proxy to the API listener and send everything else to the web listener. Forward the original path. Keep both ports private. A listener without `BufferedOnly` exposes the full app. A restricted listener returns 404 for unmarked matches and method mismatches. A restricted listener never redirects a rejected request to a wildcard or a second engine. Authorization still belongs in the application.

Check `engine`, `engine_reason` and `buffered_only` in startup logs or inspect `handle.Listeners()` after `app.Start`. A listener with an explicit `Engine` and no `Mode` pins that engine. A listener can also choose `HTTPAuto` or `HTTPFast` with its own `Engine`. Combining `HTTPDefault` with an explicit listener engine is an error.

Both listeners share the Go runtime. [Choose one performance profile](#choose-an-application-performance-profile) for the process or use separate processes for independent memory budgets.

## Pick limits for your workload

The defaults below apply when you call `fastengine.New()`. The example overrides three of them. Negative limits and timeouts fail at server creation.

| Setting | Default | What it controls |
| --- | --- | --- |
| `MaxRequestBodySize` | 4 MiB | Upload limit before middleware. A stricter route limit still runs afterward. |
| `MaxResponseBodySize` | 8 MiB | Total buffered output per response across all writes. If a write exceeds the limit, it returns `ErrResponseTooLarge`. The client receives HTTP 500 even if earlier writes succeeded. |
| `ReadBufferSize` | 16 KiB | Space for the request line and headers. Allow room for cookies and authorization. |
| `WriteBufferSize` | 16 KiB | Buffer for responses that fasthttp sends. |
| `Concurrency` | 4,096 | Simultaneous connections. Excess connections can receive 503. |
| `MaxActiveHandlers` | Disabled | Maximum simultaneous handlers across all routes. |
| `QueueTimeout` | Disabled | Time to wait for a handler slot. On expiry the server sends 503 and closes the connection. |
| `forest.WithReadTimeout` | 15 s | Time to read the entire request. The standard server applies it to headers only. |
| `IdleTimeout` | 60 s | Wait for another request on a persistent connection. |
| `WriteTimeout` | 30 s | Time to write a response to the socket. |
| `HandlerTimeout` | Disabled | Cooperative request deadline. After expiry, the engine sends 504 when the handler returns. |
| `GCPercent` | 400 | Target heap growth between garbage collections. A negative value leaves the percentage alone. |
| `DisableAutoMemoryLimit` | `false` | Set to `true` to skip [automatic memory limit detection](#manage-garbage-collection) on Linux. |

The three socket timeouts can fire up to one second early, or a sixteenth of the shortest one if that is less. They never fire late.

Pass `c.Context()` to database calls and other downstream operations so they can stop on deadline. A handler that ignores cancellation can keep running. The context is cancelled when the handler finishes or the shutdown budget expires. A client disconnect alone does not promptly cancel a running handler.

Each concurrent request can hold an upload and a response at the same time. Choose limits together, then measure peak memory under load. Set an upstream body limit as well if your proxy buffers requests.

Forest v0.9.0 releases response state after each flush. On Unix systems a plain TCP or Unix socket can wait for the next request without holding a read buffer. TLS, wrapped connections and Windows use the normal connection reader. Partially read messages and pipelined requests still need buffer space. Measure memory with both idle keep-alive connections and active uploads at the connection count your proxy maintains.

On a Forest-managed standard listener, `c.Param("id")` can read a captured value without creating a Go path-value map. Calling `c.Request()` exposes the matched values to standard Go handlers. Applications that wrap `app.ServeHTTP` in their own middleware also receive those values on the original request.

## Limit simultaneous handlers

A service can keep hundreds of HTTP connections open while admitting a smaller number of handlers at once. For a CPU-bound API, this can reduce the time the slowest requests spend competing for CPU. Use a separate limit for the connections themselves. The engine buffers each request before queuing it, so queued uploads still consume memory.

Try this change before you pass the engine to `forest.New`. These are starting values for a four-core service.

```go
engine.MaxActiveHandlers = 8
engine.QueueTimeout = 50 * time.Millisecond
```

The queue is shared by every route on this listener. The handler deadline starts after admission. If all eight slots are busy for the full wait, the new request gets 503 before any application middleware runs. A zero queue timeout waits for a free slot or shutdown. Setting a queue timeout without a positive handler limit is a configuration error. During shutdown the server releases waiting requests and gives running handlers their normal shutdown budget.

Replay the same traffic with the limit disabled and enabled. Compare completed requests per second, p99, memory and 503 counts. Include queue time at the client. A small limit can starve handlers that wait for SQL, Redis or another service. Avoid synchronous calls back into the same saturated listener because the waiting handlers can occupy every slot.

## Manage garbage collection

The default performance profile is **auto**. A standard-only app keeps Go’s current settings. If a fast listener starts, it checks the Linux memory limit before raising the default heap growth target from 100 to 400. Every listener and worker in the process shares those settings.

### Choose an application performance profile

Use `forest.WithPerformance` to tell Forest which tradeoff matters for your service. The profile controls garbage collection independently of the [HTTP mode](#choose-automatically-or-override-the-engine). Both default to `auto`.

| Profile | Go constant | When to choose it |
| --- | --- | --- |
| `auto` or empty | `forest.ProfileAuto` | Start here. Keep the selected engine’s policy, including its explicit GC settings. |
| `memory` | `forest.ProfileMemory` | Start at 100% heap growth when RAM is tight. More frequent collections may reduce request throughput and raise p99. |
| `balanced` | `forest.ProfileBalanced` | Use 400% growth on either engine for a middle ground. |
| `throughput` | `forest.ProfileThroughput` | Try 1600% growth if the service allocates heavily and has memory to spare. Check peak memory and tail latency under load. |

To switch profiles without rebuilding, import `os` and pass the environment value in your app. This example also sets a 128 MiB Go memory target. Choose a budget that fits your service.

```go
app := forest.New(nil, forest.WithPerformance(forest.PerformanceConfig{
	Profile:     forest.PerformanceProfile(os.Getenv("FOREST_PROFILE")),
	MemoryLimit: 128 << 20,
}))
```

```bash
FOREST_PROFILE=throughput ./ranger-api
FOREST_PROFILE=memory ./ranger-api
FOREST_PROFILE=auto ./ranger-api
```

The app reads `FOREST_PROFILE` explicitly. You can pass `forest.ProfileThroughput` directly in code instead. Unknown names and negative memory limits fail initialization. An empty profile with a memory budget keeps automatic GC selection.

Forest applies overrides once, after managed listeners are ready. They stay in effect after shutdown. Use one policy per process. In `auto`, a positive engine `GCPercent` takes priority over an implicit engine default, regardless of listener order. Conflicting positive values fail startup unless you set a single target with the application profile, the application’s `GCPercent` or `GOGC`. Engines that fall back to the standard server contribute no settings.

Constructing the app or calling `ServeHTTP` directly leaves Go’s settings alone.

- A positive `GCPercent` overrides the profile. Values above 2,147,483,647 fail startup because the Go runtime stores this setting as a signed 32-bit integer. A negative value keeps the current target. An explicit `GOGC` takes precedence over both.
- `MemoryLimit` is a soft target in bytes. Forest preserves a tighter existing runtime limit. It also caps an explicit budget at 90% of the detected Linux cgroup limit unless you set `DisableAutoMemoryLimit: true`. An explicit `GOMEMLIMIT` takes precedence.

### Check the automatic memory limit

On Linux Forest reads the current cgroup and its visible parents. It uses **90% of the smallest finite hard limit** it finds in `memory.max` (v2) or `memory.limit_in_bytes` (v1). If no limit is readable, the group is unlimited or the process runs outside Linux, Forest skips the cgroup cap. Restart the process after changing the container limit to pick up the new value.

For a 768 MiB container the automatic target is about 691.2 MiB. When Forest applies the automatic limit for a managed listener, look for both values in bytes in its startup log.

```text
forest: Go memory limit set memory_limit_bytes=724775731 cgroup_limit_bytes=805306368
```

[Go’s memory limit](https://go.dev/doc/gc-guide#Memory_limit) is a soft target for memory the runtime manages. The collector can exceed it, especially when most of the heap is still in use. Native allocations, external memory mappings and other processes sharing the container need their own room. The kernel can still kill a process under memory pressure.

### Reserve more headroom

Set `GOMEMLIMIT` at deployment to cover startup work before the listener opens, or to leave more than 10% free. For example, this leaves 168 MiB of a 768 MiB budget outside the Go target.

```bash
GOMEMLIMIT=600MiB ./ranger-api
```

Forest respects an explicit `GOMEMLIMIT`, including `off`. When the fast engine manages its own settings, it preserves any finite limit already set with `debug.SetMemoryLimit`. To skip detection in that case, set `engine.DisableAutoMemoryLimit = true` before creating the server.

### Tune heap growth independently

A higher percentage lets Go collect less often at the cost of a larger heap. These approximate heap goals ignore roots and assume there is no tighter memory target. As Go approaches its memory limit it can collect sooner.

| Live heap | Heap goal at 100 | At 400 |
| --- | --- | --- |
| 10 MB | About 20 MB | About 50 MB |
| 200 MB | About 400 MB | About 1 GB |

The following options apply when the fast engine manages its own settings.

| To | Use |
| --- | --- |
| Set the value at deployment | `GOGC=200`. It overrides `engine.GCPercent`, and `GOGC=100` restores Go’s default. |
| Set the value in code | `engine.GCPercent = 200` |
| Keep automatic memory protection only | `engine.GCPercent = -1` |
| Manage both settings yourself | `engine.GCPercent = -1` and `engine.DisableAutoMemoryLimit = true` |
| Keep a value your application already chose | Call `debug.SetGCPercent` before `Listen`. The engine changes it only if it is still 100 or you set `GCPercent`. |

When the engine sets the default percentage it logs `gc_percent=400`. Run a representative load test with `GODEBUG=gctrace=1` to see each collection and its heap goal. Compare peak container memory and request latency. If the live data alone fills the budget, reduce cache sizes or concurrency, or increase the container limit.

### Test a lower p99 with a fixed memory budget

When the slowest requests coincide with frequent collections, compare two fresh processes at the same arrival rate. Keep the same soft limit for both. For a small, dedicated API with room for a 128 MiB Go memory target plus overhead, start with the existing setting.

```bash
GOMEMLIMIT=128MiB GOGC=400 ./ranger-api
```

Stop the process, then try a higher growth target for the same traffic.

```bash
GOMEMLIMIT=128MiB GOGC=1600 ./ranger-api
```

The second run can spend less time collecting short-lived objects. It can also use substantially more memory or collect more aggressively near the limit. These settings affect every listener and background worker in the process. Choose a budget from the service's measured live heap and container headroom. Keep the higher target only if p99 improves repeatedly, p99.9 and errors stay within budget and peak memory fits. Test with the real database and Redis pool before rollout.

## Keep streaming routes on the standard server

Choose one engine per managed listener. Keep the default for WebSockets, server-sent events, flush-based NDJSON or chunks, large file streams, response trailers, and handlers that rely on disconnect notification. The buffered engine rejects upgrades and Forest’s flush-based stream helpers with 501. It does not automatically switch engines for a particular path. Other writes, including a file copied to the response, count against the response limit.

To switch back from the first example, remove `forest.WithHTTPEngine(engine)` and the unused configuration, then restart the service. Go still honors `GOGC` and `GOMEMLIMIT` from the environment. If a separate HTTP server calls `app.ServeHTTP`, that server already owns the transport. For HTTP/2 use an appropriately configured standard Go server or terminate it at a proxy.

## Verify the change

First run the same status, header, cookie and response-body checks against both listeners. A direct `httptest.NewRecorder` call exercises your handler and skips both network servers. Compare throughput, p95 and p99 latency, memory and errors over real connections, with the same concurrency and payloads. Repeat with authentication and storage enabled before rolling out.

[Graceful shutdown](/docs/reliability-standalone/graceful-shutdown) works through `app.ListenContext` and `app.Close`. During a deployment, check that a request already in progress can finish before shared services close.

## Manage listeners, TLS, HTTP/2, h2c and Unix sockets

Forest manages supplied listeners, HTTPS with HTTP/2 ALPN negotiation, explicit plaintext HTTP/2 (`h2c`), Unix domain sockets, multiple coordinated listeners, and operational pause/resume through the same application lifecycle (`Bootstrap`, graceful drain, `BeforeShutdown`, `OnModuleDestroy`, and `OnAppShutdown`).

### Configure the managed standard server

Use `forest.WithServerConfig` to tune timeouts, header limits, HTTP/2 settings, or explicit `h2c` on Forest’s default `net/http` server:

```go
app := forest.New(modules,
	forest.WithServerConfig(forest.ServerConfig{
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}),
)
```

`ReadTimeout` and `WriteTimeout` remain disabled by default so streaming routes, SSE, and WebSockets are not cut off early. `IdleTimeout` defaults to 120 seconds unless `DisableIdleTimeout` is set.

### Serve a supplied listener, TLS, h2c or Unix socket

| Method | Purpose |
| --- | --- |
| `app.ServeListener(ctx, ln)` | Serve an already-bound `net.Listener` (such as a systemd socket or test listener) through Forest’s lifecycle. |
| `app.ListenTLSContext(ctx, addr, certFile, keyFile)` | Serve HTTPS on TLS 1.2+ with HTTP/2 (`h2`) and HTTP/1.1 ALPN negotiation by default. |
| `app.ListenTLSConfig(ctx, addr, tlsCfg)` | Serve HTTPS using a custom `*tls.Config` (cloned before defaults are applied). |
| `app.ListenUnixContext(ctx, path)` | Bind a Unix domain socket, safely clean stale sockets without disturbing live ones, and remove the socket file on shutdown. |
| `app.ServeListeners(ctx, cfgs...)` | Bind and serve multiple `ListenerConfig` endpoints concurrently with coordinated draining. |
| `app.Start(ctx, cfgs...)` | Non-blocking counterpart returning a `*forest.ServerHandle` for inspecting bound addresses, pausing/resuming acceptance, waiting, or triggering shutdown. |

Enable unencrypted HTTP/2 (`h2c`) explicitly per listener or in `ServerConfig`:

```go
err := app.ServeListeners(ctx,
	forest.ListenerConfig{Name: "public", Addr: ":8443", CertFile: "cert.pem", KeyFile: "key.pem"},
	forest.ListenerConfig{Name: "internal-h2c", Addr: "127.0.0.1:8081", EnableH2C: true},
	forest.ListenerConfig{Name: "admin-unix", Network: "unix", Addr: "/run/app/admin.sock", SocketMode: 0o600},
)
```

`EnableH2C` is off by default, cannot be combined with TLS on the same listener, and requires the standard `net/http` server (passing `fastengine` returns `forest.ErrH2CUnsupported`). You can mix engines across listeners on the same `App` by setting `ListenerConfig.Engine` on an individual endpoint.

- **Caller-supplied TLS listeners:** If you pass an already TLS-wrapped `net.Listener` (such as from `tls.Listen`), set `ListenerConfig{Listener: tlsLn, TLS: true}` so Forest configures HTTP/2 support without wrapping the listener in TLS a second time.
- **Mixed plaintext and TLS with server-level defaults:** When `WithServerConfig` sets a default `TLSConfig`, set `DisableTLS: true` on any plaintext, `h2c`, or Unix listener that should not inherit TLS.
- **Custom engine options:** On custom `HTTPEngine` listeners (such as `fastengine`), `ServerConfig` honors `ReadHeaderTimeout`, `TLSConfig` (stripping `"h2"` from ALPN while preserving other protocols), and `DisableHTTP2`. Setting `net/http`-only fields (such as `WriteTimeout`, `IdleTimeout`, `MaxHeaderBytes`, `HTTP2`, or `ConnState`) fails with `forest.ErrUnsupportedServerOption` unless the engine implements `forest.ServerConfigEngine`.

### Pause, resume and inspect bound listeners

Use `app.Start` when you need the bound addresses (for example with `:0` ports) or want to pause accepting new connections temporarily without closing the listening sockets or interrupting in-flight requests:

```go
handle, err := app.Start(ctx, forest.ListenerConfig{Addr: "127.0.0.1:0"})
if err != nil {
	return err
}
log.Printf("listening on %s", handle.Addrs()[0])

handle.Pause()  // Stops accepting new connections; in-flight requests finish normally.
handle.Resume() // Resumes accepting connections.

if err := handle.Shutdown(shutdownCtx); err != nil {
	return err
}
return handle.Wait()
```

Shutdown drains all managed listeners concurrently within the shutdown timeout and invokes `BeforeShutdown`, `OnModuleDestroy`, and `OnAppShutdown` once.

## Configure trusted proxies and client IP resolution

By default Forest does **not** trust forwarding headers (`X-Forwarded-For`, `X-Real-IP`, `Forwarded`, `X-Forwarded-Proto`, or `X-Forwarded-Host`). `c.ClientIP()` returns the immediate network peer IP (`c.PeerIP()`), preventing clients from spoofing rate-limit keys or audit logs when exposed directly.

Configure your reverse proxy networks explicitly with `forest.WithTrustedProxies` or `forest.WithTrustedProxyConfig`:

```go
app := forest.New(modules,
	forest.WithTrustedProxies("127.0.0.1/32", "10.0.0.0/8", "::1"),
)
```

For Unix-socket reverse proxies (such as local nginx or Envoy), RFC 7239 `Forwarded` headers, or hop limits, use `TrustedProxyConfig`:

```go
app := forest.New(modules,
	forest.WithTrustedProxyConfig(forest.TrustedProxyConfig{
		Networks:            []string{"10.0.0.0/8", "fd00::/8"},
		TrustUnixPeer:       true,
		Headers:             []string{"Forwarded"},
		TrustForwardedHost:  true,
		TrustForwardedProto: true,
		MaxTrustedHops:      2,
	}),
)
```

Only enable fields your proxy overwrites or sanitizes. The short form trusts `X-Forwarded-For` alone. The longer example assumes the proxy replaces `Forwarded` and validates the original host and scheme. Omit both origin flags if you only need the client IP. A malformed selected header never falls through to a lower priority source. Always check the allowed hosts before creating a public link.

Both HTTP engines apply the same rules.

- When the immediate socket peer is **not** in a trusted network (and not a trusted Unix peer), `c.IsTrustedProxy()` is `false`, `c.ForwardedClientIP()` returns `""`, and `c.ClientIP()` returns `c.PeerIP()`.
- When the immediate socket peer **is** trusted, Forest walks all `X-Forwarded-For` (or `Forwarded`) header lines from **right to left**, skipping only consecutive trusted proxy hops and stopping at the first untrusted client IP. Any malformed entry halts traversal so a client cannot spoof an entry to its left.
- Use `c.PeerIP()` / `c.PeerAddr()` for the direct socket peer, `c.ForwardedClientIP()` for the verified forwarded client IP only, `c.ClientIP()` for the effective client IP, and `c.ClientScheme()` / `c.ClientHost()` for proxy-aware scheme and host resolution.
