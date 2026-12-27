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

## Follow a request through nested groups

A ranger can read a trail as JSON or subscribe to its updates over Server-Sent Events (SSE). Both routes inherit the trail guard and share one SQL connection pool. A rejected request should skip the query. Closing a live stream should release the trail middleware first, then the park middleware.

Save this as `stream_test.go` in a Forest module. Run `go get modernc.org/sqlite` if you need the SQLite driver, then `go test -v stream_test.go`. [e2e.Start](/reference/e2e#Start) serves the app on an available loopback port. The fixed bearer token stands in for an authenticated test user.

```go
package example_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
	_ "modernc.org/sqlite"
)

func TestTrailStream(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE trails (park, id, name);
		INSERT INTO trails VALUES ('north', '7', 'Cedar Loop')`); err != nil {
		t.Fatal(err)
	}

	steps := make(chan string, 8)
	trace := func(group string) forest.Middleware {
		return func(next forest.HandlerFunc) forest.HandlerFunc {
			return func(c *forest.Ctx) error {
				steps <- "enter " + group
				err := next(c)
				steps <- "exit " + group
				return err
			}
		}
	}
	read := func(c *forest.Ctx) (string, error) {
		steps <- "query"
		var name string
		err := db.QueryRowContext(c.Context(),
			"SELECT name FROM trails WHERE park = ? AND id = ?",
			c.Param("park"), c.Param("id")).Scan(&name)
		return name, err
	}

	app := forest.New(nil)
	parks := app.Router().Group("/parks/:park", trace("park"))
	trails := parks.Group("/trails/:id", trace("trail"))
	trails.Guards(forest.GuardFunc(func(c *forest.Ctx) (bool, error) {
		steps <- "guard"
		return c.Header("Authorization") == "Bearer test-ranger", nil
	}))
	trails.GET("", func(c *forest.Ctx) error {
		name, err := read(c)
		if err != nil {
			return err
		}
		return c.OK(map[string]string{"name": name})
	})
	trails.GET("/events", func(c *forest.Ctx) error {
		name, err := read(c)
		if err != nil {
			return err
		}
		stream, err := c.SSE()
		if err != nil {
			return err
		}
		if err := stream.Send("trail", name); err != nil {
			return err
		}
		<-c.Context().Done()
		return nil
	})

	expect := func(want ...string) {
		t.Helper()
		for _, step := range want {
			select {
			case got := <-steps:
				if got != step {
					t.Fatalf("got %q, want %q", got, step)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("timed out waiting for %q", step)
			}
		}
	}
	api := e2e.Start(t, app)
	const path = "/parks/north/trails/7"
	api.Get(path).Do().ExpectStatus(403)
	expect("enter park", "enter trail", "guard", "exit trail", "exit park")

	ranger := api.AsBearer("test-ranger")
	ranger.Get(path).Do().ExpectOK().ExpectJSONPath("$.name", "Cedar Loop")
	expect("enter park", "enter trail", "guard", "query", "exit trail", "exit park")

	events := ranger.SSE(path + "/events")
	if event := events.ExpectEvent("trail", 2*time.Second); event.Data != "Cedar Loop" {
		t.Fatal(event.Data)
	}
	expect("enter park", "enter trail", "guard", "query")
	events.Close()
	expect("exit trail", "exit park")
}
```

SQLite creates a separate in-memory database per connection. The test limits the pool to one connection so both routes see the same row. The query finishes before the stream opens, freeing that connection for other requests.

The channel records events from the server goroutine. The client receives `Cedar Loop` while the handler waits for cancellation. Calling `events.Close()` ends the request and lets both middleware wrappers finish. To serve an ongoing feed, replace the wait with a loop that sends changes and exits when `c.Context().Done()` closes.
