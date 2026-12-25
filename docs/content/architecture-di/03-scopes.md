# Choose provider lifetimes

Load a record once for a guard and a handler, isolate it from other requests, and decide whether each additional dependency belongs to the application or the request.

## Decide where a value should live

A service can outlive thousands of HTTP requests. A mutable field holding the current user's trail selection would then be visible to the next request. A request scope gives each request a place to keep temporary data while still letting multiple components share it during that one request.

| Registration | Cache location | Suitable example |
| --- | --- | --- |
| `Provider` or `Factory` | Container that owns the registration | Concurrently usable connection pool |
| `ScopedProvider` or `ScopedFactory` | Container performing the resolution | Request-local cache of loaded records |
| `TransientProvider` or `TransientFactory` | No cached result | A formatter with a fresh scratch buffer |

Forest creates a child container for each HTTP context. Resolve a scoped provider through `c.Container()` inside a handler or guard. Resolving it on `app.Container()` instead caches it in the application container. That distinction is easy to miss in a controller constructed at startup.

Each request below uses the same directory. A guard and handler on request A can share its cached trail. Request B gets its own cache.

```mermaid
flowchart TD
    S[Shared directory] --> A[Request A]
    S --> B[Request B]
    A --> CA[Cache A]
    B --> CB[Cache B]
    CA --> HA[Handler A]
    CB --> HB[Handler B]
```

## Share a lookup during one request

A guard loads a trail before allowing edits. The handler needs the same record to build its response. Keep the repository on a singleton and give each request a cache. Both the guard and handler call `forest.Inject` on the request context.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest"
)

type Trail struct {
	ID       string `json:"id"`
	Archived bool   `json:"archived"`
}
type Lookup func(context.Context, string) (Trail, error)
type Current struct{ Trail Trail }
type Routes struct{ lookup Lookup }

func (r Routes) Routes(router *forest.Router) {
	available := forest.GuardFunc(func(c *forest.Ctx) (bool, error) {
		current, err := forest.Inject[*Current](c)
		if err != nil {
			return false, err
		}
		current.Trail, err = r.lookup(c.Context(), c.Param("id"))
		if err != nil {
			return false, err
		}
		return !current.Trail.Archived, nil
	})
	router.GET("/editable/:id", func(c *forest.Ctx) error {
		current, err := forest.Inject[*Current](c)
		if err != nil {
			return err
		}
		return c.OK(current.Trail)
	}).Guards(available)
}

func EditModule(load Lookup) *forest.Module {
	return forest.NewModule("edit").
		Providers(forest.ScopedProvider(func() *Current { return &Current{} })).
		Controllers(Routes{lookup: load})
}
```

This endpoint reports whether a record is available for editing. Attach your user authorization check as a separate guard before returning private data. An archived record stops at the guard with `403`. A successful request reads its record once. The next visitor gets a different `*Current` even if the ID is identical.

For per-use resources such as a scratch buffer, register a transient. These two calls inside a single handler then return separate buffers.

```go
// In the module definition, import "bytes".
mod.Providers(forest.TransientProvider(func() *bytes.Buffer { return new(bytes.Buffer) }))

// Inside the handler.
left, err := forest.Inject[*bytes.Buffer](c)
if err != nil { return err }
right, err := forest.Inject[*bytes.Buffer](c)
if err != nil { return err }
```

A constructor argument fixes the dependency at construction time. Keep request-specific resolution close to a handler, guard or interceptor where the child container already exists.

## Avoid capturing a shorter lifetime

A singleton constructor is called when the application resolves its dependencies. If its argument is a scoped object, the singleton can keep that object for the rest of its own lifetime. Similarly, a transient injected once into a controller constructor is created once for that constructor call.

Prefer a controller that holds a concurrent service and passes the specific request data to it. A service that needs the same record in several places can accept a per-request cache or an explicit operation object. This keeps the service usable from background jobs and makes lifetime visible in its API.

Startup validation eagerly resolves singletons. An unused scoped constructor can still fail on its first actual request. Exercise every scoped registration in a test, including a missing dependency or failed factory where appropriate. Return errors from `Resolve` when failure is recoverable. `MustResolve` panics on resolution failure.

## Create a scope outside HTTP

A [worker](/docs/ai-workflows-mcp/workers) can create a child per job and reuse it for all operations in that job. Given the initialized edit module, pass the same cache through all operations that need the loaded record.

```go
scope := app.Container().Child()
cache, err := forest.Resolve[*Current](scope)
if err != nil {
	return err
}
return process(ctx, cache)
```

[ResolveScopedFrom](/reference/forest#ResolveScopedFrom) creates a fresh child for each call. Use one explicit [Container.Child](/reference/forest#Container.Child) when several resolutions must share the same cache. Close files or database transactions at the operation boundary yourself. The application's destruction hooks operate on its own instances.

A scope limits who receives an object. Concurrent goroutines in one request can still touch that object at the same time. Protect shared mutable state or keep it immutable. Run `go test -race . -run 'TestStandalone|TestAppModules'` alongside the example and review [startup and shutdown](/docs/architecture-di/lifecycle) before adding long-lived resources.

## Test identity across real requests

Save as `scopes_test.go` and run `go test -race -v scopes_test.go`. The test uses one application for both requests and counts constructor calls with an atomic counter. No global reset is required between test runs.

```go
package example_test

import (
	"sync/atomic"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
)

type RequestCache struct{ ID int64 }
type Formatter struct{ Buffer [16]byte }

func TestScopeBoundaries(t *testing.T) {
	var next atomic.Int64
	mod := forest.NewModule("reports").Providers(
		forest.ScopedProvider(func() *RequestCache {
			return &RequestCache{ID: next.Add(1)}
		}),
		forest.TransientProvider(func() *Formatter {
			return &Formatter{}
		}),
	)
	app := forest.New([]*forest.Module{mod})
	app.Router().GET("/scope", func(c *forest.Ctx) error {
		first, err := forest.Resolve[*RequestCache](c.Container())
		if err != nil {
			return err
		}
		second, err := forest.Resolve[*RequestCache](c.Container())
		if err != nil {
			return err
		}
		a, err := forest.Resolve[*Formatter](c.Container())
		if err != nil {
			return err
		}
		b, err := forest.Resolve[*Formatter](c.Container())
		if err != nil {
			return err
		}
		return c.OK(map[string]any{
			"id":             first.ID,
			"sharedCache":    first == second,
			"freshFormatter": a != b,
		})
	})

	api := e2e.Start(t, app)
	for _, id := range []int{1, 2} {
		api.Get("/scope").Do().ExpectOK().
			ExpectJSONPath("$.id", id).
			ExpectJSONPath("$.sharedCache", true).
			ExpectJSONPath("$.freshFormatter", true)
	}
}
```

The first response has ID 1 and the second has ID 2. Within both requests the two cache lookups agree and the two formatter instances differ. Change `ScopedProvider` to `Provider` and watch the second ID assertion fail. Change it to `TransientProvider` and the first response will already have `sharedCache: false`.
