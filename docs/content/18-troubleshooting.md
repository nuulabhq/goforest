# Troubleshooting Forest

Search for the stable part of the message. For example, in `forest: DI initialization failed: … forest: no provider registered for type *catalog.Store`, start with **no provider registered**. The first part tells you when Forest failed. The last part identifies the missing type.

| Symptom | First check |
| --- | --- |
| The project will not build or the wrong site opens | [Toolchain, CLI and ports](#toolchain-cli-and-ports) |
| Startup fails before a route is mounted | [Dependency injection](#dependency-injection) |
| A handler panics or returns 404 or 422 | [Routing and validation](#routing-and-validation) |
| SQL fails before connecting or a document disappears | [Database connections and queries](#database-connections-and-queries) |
| A repeated write returns 400, 409 or 422 | [Idempotency keys](#idempotency-keys) |
| A healthy endpoint starts returning 503 or 504 | [Readiness and timeouts](#readiness-and-timeouts) |
| An MCP client gets 401 or 403, or a model stops early | [MCP and AI](#mcp-and-ai) |

If a failure crosses process boundaries, capture the response status, a request or trace ID and the time of the failure. [Follow a trace in Observe](/docs/observability-benchmarks/observe) to locate the operation that recorded the error. Remove tokens and private payloads before sharing logs.

The checks below target Forest v0.6.0. Run commands that refer to `./orm`, `./mcp` or other Forest packages from the framework checkout. Run commands that inspect your dependency version in your application directory.

## Toolchain, CLI and ports

### go.mod requires go >= 1.26.0

Run `go version` and `go env GOTOOLCHAIN GOMOD GOWORK` in the failing shell. Confirm that the selected module is yours and that the Go toolchain in the build environment meets the module's minimum. Check CI and the build stage of the container as well. On a checkout of Forest, the requirement is declared in [go.mod](https://github.com/nuulabhq/goforest/blob/v0.6.0/go.mod).

### unknown flag: --orm

Check `forest new --help` on the same executable that failed. The project command takes a name and an optional `--module`. Passing `--orm=postgres`, `--graphql`, `--auth=passport`, `--mcp` or `--resilience` to this command fails before project creation.

```bash
forest version
forest new --help
forest new trail-api --module example.com/trail-api
cd trail-api
go list -m github.com/nuulabhq/goforest
```

Expect a new `go.mod` and a `modules/greeting` directory. Register additional features in Go. If the module version differs from the CLI release, follow [Upgrading Forest](/docs/upgrading). See the [CLI guide](/docs/cli-deployment) for installation and the [CLI playground](/playground?tab=cli) for a command you can customize.

### forest: failed to listen on :8080

The rest of the line comes from the operating system. If it says `address already in use`, check which service owns the port. On macOS, run `lsof -nP -iTCP:8080 -sTCP:LISTEN`. To leave that service running, change your local application's listen address to `app.Listen("127.0.0.1:8081")` and use port 8081 in the requests below.

**Seeing another site?** In v0.6.0, `make docs-dev` starts the Forest guides on port 4500. The unmodified v0.5.0 tag used 4173. Check the URL Nuxt prints. Your application's `/docs` on port 8080 serves its own API when OpenAPI is enabled. See [how to run the docs](/docs/cli-deployment).

## Dependency injection

[Reproduce a constructor failure and prove the fix](/docs/troubleshooting/provider-failures) without opening a port.

### forest: no provider registered for type

Reproduce a missing provider in a temporary file named `catalog_test.go`. Run it from a Go module that depends on Forest. This first run should **fail**.

```go
package catalog

import (
    "testing"

    "github.com/nuulabhq/goforest"
)

type Store struct{}
type Catalog struct{ store *Store }

func TestCatalog(t *testing.T) {
    mod := forest.NewModule("catalog").Providers(
        forest.Provider(func(s *Store) *Catalog { return &Catalog{store: s} }),
    )
    app, err := forest.CreateApplicationContext(t.Context(), []*forest.Module{mod})
    if err != nil {
        t.Fatal(err)
    }
    defer app.Close(t.Context())
    c, err := forest.Resolve[*Catalog](app.Container())
    if err != nil || c == nil || c.store == nil {
        t.Fatalf("catalog has no store, resolve returned %v", err)
    }
}
```

```bash
go test -v catalog_test.go
```

```text
forest: DI initialization failed: while constructing *catalog.Catalog (arg 0: *catalog.Store): forest: no provider registered for type *catalog.Store
```

Argument zero is the first constructor parameter. The module registers a constructor for `*Catalog` but supplies no `*Store`. Replace the `mod :=` block with the following code.

```go
mod := forest.NewModule("catalog").Providers(
    forest.Value(&Store{}),
    forest.Provider(func(s *Store) *Catalog { return &Catalog{store: s} }),
)
```

Run `go test -v catalog_test.go` again. Expect `PASS: TestCatalog`. The test also verifies that resolving the catalog returns a usable store. A value of type `Store` and a pointer of type `*Store` have distinct registration keys. For an interface, register both its implementation and the interface binding with [Bind](/reference/forest#Bind).

See [provider registration](/docs/architecture-di), [Provider](/reference/forest#Provider) and the [container source](https://github.com/nuulabhq/goforest/blob/v0.6.0/container.go).

### forest: circular dependency detected

If constructing `A` needs `B` and constructing `B` needs `A`, changing registration order leaves the cycle intact. Read the chain in the error. Move the shared operation into a third provider, or move the call that coordinates both providers into a higher-level service. Run the failing startup test again. The [container regression test](https://github.com/nuulabhq/goforest/blob/v0.6.0/forest_test.go) demonstrates the two-constructor cycle.

```bash
go test -count=1 -v . -run '^TestCircularDependencyDetection$'
```

### forest: provider not registered in selected module

`app.Select("tasks")` returns `forest: module not found` if that module was never included in the initialized graph. Check the exact name passed to `NewModule` and the root imports first.

If selection succeeds, `forest.GetFrom[T](ref, true)` checks that the selected module declares `T`. For example, importing `billing` into `tasks` lets the graph resolve a billing service, but the provider belongs to `billing`. Select `billing` for a strict lookup. Use `false` only when lookup across modules is intentional. The [standalone tests](https://github.com/nuulabhq/goforest/blob/v0.6.0/standalone_test.go) demonstrate both outcomes.

## Routing and validation

[Distinguish a 404 from a 422](/docs/troubleshooting/http-failures) with a handler counter.

### forest: unsupported route handler type

[Router.Add](https://github.com/nuulabhq/goforest/blob/v0.6.0/router.go) checks the handler's concrete type when mounting the route. A plain function declared as `func(http.ResponseWriter, *http.Request)` needs conversion to `http.HandlerFunc`. Given a standard Go handler named `hello`, register `r.GET("/hello", http.HandlerFunc(hello))`. For a Forest request and response pair, use [Handle](/reference/forest#Handle).

### HTTP 404 on a registered route

Check the method, global prefix, version, module prefix and controller prefix. For an application with `WithGlobalPrefix("/api")`, try `/api/greetings/Gopher`. A [standalone application](/docs/reliability-standalone) has no HTTP routes. If OpenAPI is enabled at its default location, inspect `/openapi.json` on the **application** port and compare its paths with the request.

### HTTP 422 validation_error

With the [Getting Started service](/docs/getting-started) running, compare these two requests.

```bash
curl -i 'http://localhost:8080/api/greetings/A'
curl -i 'http://localhost:8080/api/greetings/Gopher?format=loud'
```

The first response is 422. Read `details` for the field and rule. The `name` path parameter requires at least two characters. The second response is 200 with `{"message":"TIMBER, Gopher!"}`. For custom DTOs, match the binding tag to the named route segment and verify the field is exported. See [HTTP controllers](/docs/http-controllers).

```bash
go test -count=1 -v . -run '^Test(AppModulesDIValidationAndOpenAPI|HTTPVersioningNeutralMultiAndGlobalPrefixOrder)$'
```

## Database connections and queries

### orm: unsupported dialect

`orm.OpenSQL("unlisted", "")` returns `orm: unsupported dialect "unlisted"` before trying to open a connection. Compare your configured name with [SupportedDialects](/reference/orm#SupportedDialects). If the registered driver uses a different name, open the pool with `sql.Open` and pass the appropriate dialect to [NewSQL](/reference/orm#NewSQL).

### sql: unknown driver "pgx" (forgotten import?)

In a binary with no SQL drivers registered, `orm.OpenSQL("pgx", "")` reaches a different failure.

```text
orm: sql.Open("pgx"): sql: unknown driver "pgx" (forgotten import?)
```

Add `_ "github.com/jackc/pgx/v5/stdlib"` to the application's imports and run `go mod tidy`. Confirm `sql.Drivers()` includes `pgx`. Use a real DSN and check the result of `eng.Ping(ctx)` with a deadline. Forest runs `SELECT 1` for this check. A successful open alone does not verify connectivity. See [OpenSQL](/reference/orm#OpenSQL) and the [driver matrix](/docs/compatibility).

### A historical query returns current data

Inspect the SQL and arguments with `q.ToSQL()` before executing the query. The [query builder](https://github.com/nuulabhq/goforest/blob/v0.6.0/orm/query.go) only appends a time-travel clause when the dialect provides one for the requested mode. For example, the tests check `VERSION AS OF 42` on Databricks and `FOR SYSTEM_TIME AS OF` for a timestamp on BigQuery. If the clause is absent, stop the historical read and choose a supported mode. [Compare generated SQL](/playground?tab=orm).

### nosql: document not found

Check `errors.Is(err, nosql.ErrNotFound)` after `Get`. Verify the exact collection, key and store instance used for `Put`. A new memory store starts empty. A new Redis prefix addresses a different hash. Run the [store tests](https://github.com/nuulabhq/goforest/blob/v0.6.0/nosql/nosql_test.go) to compare a successful lookup with one after deletion.

```bash
go test -count=1 -v ./nosql -run '^TestMemoryStoreCollectionAndDIModule$'
```

## Idempotency keys

These responses come from the [idempotency interceptor](/reference/idempotency#Interceptor). It protects POST, PUT, PATCH and DELETE by default. A 422 with `IDEMPOTENCY_FINGERPRINT_MISMATCH` has a different cause from a DTO validation error.

| HTTP | Message | How to recover |
| --- | --- | --- |
| 400 | `idempotency: Idempotency-Key header is required` | With `RequireKey` enabled, supply one key for the logical operation and keep it for retries. |
| 409 | `idempotency: a request with this Idempotency-Key is already in progress` | Wait for the original operation to finish. Repeat the same request with the same key. |
| 422 | `idempotency: Idempotency-Key was previously used with a different request payload` | Check method, path and raw body bytes, including whitespace. Restore the original request for a retry. Use a new key only for an independent operation. |

The [replay test](https://github.com/nuulabhq/goforest/blob/v0.6.0/idempotency/idempotency_test.go) sends the same request twice and checks `Idempotent-Replayed: true` with a single handler execution. It also exercises a changed body and concurrent requests.

```bash
go test -count=1 -v ./idempotency -run '^TestIdempotencyHTTPReplayMismatchInFlightAndEncryption$'
```

## Readiness and timeouts

[Find where a request timed out](/docs/troubleshooting/timeouts) and verify downstream cancellation.

### HTTP 503 shutting_down

During shutdown, `/ready` can return `{"status":"shutting_down"}` before the server stops accepting connections. Check the process signal and deployment events. Direct traffic to a ready instance and let the old one drain. A different 503 body can indicate a failing health check or a resilience policy.

### resilience: circuit breaker is open

The default [HTTP interceptor](https://github.com/nuulabhq/goforest/blob/v0.6.0/resilience/http.go) maps an open circuit to 503 and sets `Retry-After`. A named circuit includes its name in the message. Respect the delay and inspect the original downstream failures. For `resilience: bulkhead capacity exceeded`, also 503, check concurrent requests, queue depth and slow operations before raising limits.

### resilience: operation timed out

A timeout maps to 504 unless a custom fallback handles it. Propagate the attempt context into downstream calls, then compare the per-attempt timeout with the total request deadline and retry count. Test slow calls with [resilience policies](/docs/reliability-standalone).

```bash
go test -count=1 -v ./resilience -run '^Test(RetryTimeoutAndFallback|CircuitBreakerTransitionsAndBulkheadAndHedge|ResilienceHTTPInterceptorAndModulePresets)$'
```

## MCP and AI

### HTTP 401 or forbidden origin

For a protected `/mcp` endpoint, inspect the `WWW-Authenticate` header on a 401 and check the resource at `/.well-known/oauth-protected-resource/mcp`. Compare the resource URL and expected scopes with the client's configuration. For 403 `forbidden origin`, compare the browser's exact origin with `AllowedOrigins`. For `forbidden host`, compare the request host with `AllowedHosts`. Keep the allowlists scoped to the intended client and server. See the [MCP integration test](https://github.com/nuulabhq/goforest/blob/v0.6.0/mcp/gaps_test.go).

### ai: budget exceeded

Inspect the usage and cost returned with [ErrBudgetExceeded](/reference/ai#ErrBudgetExceeded). Check the selected model's prices, output limit and number of steps before submitting another call. If the error is `ai: model "fast" not registered`, check the key in the service's model registry first. The [AI guide](/docs/ai-workflows-mcp) covers model configuration.

```bash
go test -count=1 -v ./mcp ./ai -run '^Test(MCPOAuthMetadataAndOriginChecks|AIPricingAndBudgetEnforcement)$'
```

## If the problem persists

Capture `go version`, `go list -m github.com/nuulabhq/goforest`, the smallest failing [application test](/docs/testing-e2e) and the first wrapped error. For HTTP failures include the method, path, status and request ID. Remove credentials, cookies, personal data and connection strings before sharing logs.
