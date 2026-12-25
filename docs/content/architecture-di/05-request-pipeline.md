# Trace the request pipeline

Protect writes during a catalog rebuild, normalize submitted values and decide where to produce an error response in the HTTP pipeline.

## Pick the layer that has the information

A trail editor wants to reject writes while a catalog rebuild is in progress. It also wants to remove accidental spaces in a submitted title. The read-only check needs the operation and application state. The title transformation needs a decoded request object. Putting both in a single middleware would require reading the body before the normal binder.

| Stage | Input | Typical responsibility |
| --- | --- | --- |
| Middleware | HTTP context and next function | Request IDs, response headers, recovery |
| Guard | HTTP context | Permit or reject access to an operation |
| Interceptor | HTTP context and next function | Record elapsed time or wrap downstream work |
| Pipe | Decoded request value | Normalize fields before validation |
| Handler | Validated request | Perform the application operation |
| Exception filter | Returned error | Map an error to a client response |

For a typed route, the guard decides whether the request reaches the interceptor. A propagated error returns through the wrappers before exception filters handle it. The successful path skips the filters.

```mermaid
flowchart TD
    M[Middleware] --> G{Guard}
    G -->|Deny| F[Error filters]
    G -->|Allow| I[Interceptor]
    I --> B[Bind and pipe]
    B --> V{Valid?}
    V -->|No| F
    V -->|Yes| H[Handler]
```

## Apply a write policy to one endpoint

Pass a server-owned rebuild flag and a storage callback into a route registration function. Only edits need the guard, so reads can continue while a rebuild runs. The built-in pipe normalizes titles before field validation.

```go
package example

import (
	"context"
	"sync/atomic"

	"github.com/nuulabhq/goforest"
)

type Change struct {
	ID   string `path:"id" json:"-" validate:"required"`
	Name string `json:"name" validate:"required,min=2"`
}
type Update func(context.Context, string, string) error

func MountEdits(app *forest.App, rebuilding *atomic.Bool, save Update) {
	writable := forest.GuardFunc(func(c *forest.Ctx) (bool, error) {
		if rebuilding.Load() {
			c.SetHeader("Retry-After", "30")
			return false, forest.ServiceUnavailable("catalog rebuild in progress")
		}
		return true, nil
	})
	app.Router().PUT("/catalog/:id", forest.Handle(
		func(c *forest.Ctx, edit Change) (Change, error) {
			return edit, save(c.Context(), edit.ID, edit.Name)
		},
	)).Guards(writable).Pipes(forest.TrimStringsPipe())
}
```

Register this before bootstrap. Enable `forest.RequestID()` with `app.Use` when callers need a request identifier in error reports. Send a request to a running application.

```bash
curl -i -X PUT http://127.0.0.1:8080/catalog/cedar \
  -H 'Content-Type: application/json' -d '{"name":"  Cedar Loop  "}'
```

An available catalog stores `Cedar Loop` and responds with `200`. A whitespace-only value fails validation with `422`. While rebuilding, the guard returns `503` before either decoding or saving. That decision covers admission to the handler. If a rebuild must exclude all concurrent writes, enforce the constraint at the storage boundary because an already admitted request can still be in flight.

The flag describes one process. To coordinate several replicas, have the guard consult your authoritative service state.

## Scope a policy

Configure global middleware, guards, interceptors, pipes and filters on the application. [Module.Guards](/reference/forest#Module.Guards) applies a guard to the controllers of a feature. A router group can further restrict a set of operations. A route builder can attach the final policy to one endpoint.

Configure the group before registering its routes. Forest combines the layers when it initializes and compiles the route pipelines. Within each stage, broader layers run before more specific layers. Middleware and interceptors wrap their downstream calls, so their completion logic runs in reverse order. Calling `next` twice can repeat the business operation.

A guard returning `false, nil` produces `403`. Return a specific HTTP error when the client needs another status. A [pipe](/reference/forest#Pipe) should return the same request type after transformation. Untyped handlers do their own decoding and do not automatically run typed binding or validation.

## Handle one failure once

Exception filters run from the most specific registration back toward global filters. Return `true` after handling an error. Return `false` when another filter should inspect it. The default filter turns validation failures into `422` with field details and unknown internal failures into `500`. Once the handler has started writing a response, a later error cannot safely replace the body.

The response can still be unwritten when middleware receives an error back from `next`. If you track status there, account for the error the outer filter will process. Use [AsHTTPError](/reference/forest#AsHTTPError) to inspect the expected status or observe the final HTTP writer.

Try sending a name containing only spaces. Expect `422` after the pipe and no handler marker. Run `go test . -run TestPipelineOrderAndProviderOverride`, then review [typed validation](/docs/http-controllers/validation).

## Verify the order

Save as `pipeline_test.go` and run `go test -v pipeline_test.go`. The recording slice belongs to one synchronous test. Production telemetry should tolerate concurrent requests.

```go
package example_test

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest"
)

func TestCatalogPipeline(t *testing.T) {
	type Change struct {
		Name string `json:"name" validate:"required"`
	}
	var events []string
	mark := func(s string) { events = append(events, s) }

	app := forest.New(nil)
	app.Use(func(next forest.HandlerFunc) forest.HandlerFunc {
		return func(c *forest.Ctx) error {
			mark("before")
			err := next(c)
			mark("after")
			return err
		}
	})
	app.UseGuards(forest.GuardFunc(func(c *forest.Ctx) (bool, error) {
		mark("guard")
		return c.Header("X-Rebuild") != "active", nil
	}))
	app.UseInterceptors(forest.InterceptorFunc(func(c *forest.Ctx, next forest.HandlerFunc) error {
		mark("intercept")
		return next(c)
	}))
	app.UsePipes(forest.PipeFunc(func(_ *forest.Ctx, value any) (any, error) {
		mark("pipe")
		if change, ok := value.(Change); ok {
			change.Name = strings.TrimSpace(change.Name)
			return change, nil
		}
		return value, nil
	}))
	app.Router().PUT("/catalog", forest.Handle(func(c *forest.Ctx, req Change) (Change, error) {
		mark(req.Name)
		return req, nil
	}))
	if err := app.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer app.Close(t.Context())

	check := func(mode string, status int, want ...string) {
		t.Helper()
		events = nil
		r := httptest.NewRequest("PUT", "/catalog", strings.NewReader(`{"name":" Cedar "}`))
		r.Header.Set("X-Rebuild", mode)
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != status || !slices.Equal(events, want) {
			t.Fatalf("status=%d events=%v", w.Code, events)
		}
	}
	check("idle", 200, "before", "guard", "intercept", "pipe", "Cedar", "after")
	check("active", 403, "before", "guard", "after")
}
```

Here the header simulates a server condition. In a real rebuild, consult server-owned state in the guard. The blocked request exits before the body is decoded. The middleware's final marker still runs because the guard returns through the middleware wrapper.
