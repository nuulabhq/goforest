# Learn Forest by building a trail log

Build a small HTTP API that records the length of a hike. Start with an empty list, save a trail, reject a bad edit, then prove the original trail survived. The same request types will describe the API in your browser.

You need **Go 1.26.0 or later**, two terminals and `curl`. This guide uses **Forest v0.7.0**. The database runs in memory. You can leave the CLI, Docker and database drivers out of this project.

- **Following along in a new project?** Start at step 1. Each step builds on the files from the previous step.
- **Working in the Forest checkout?** Run `go run ./docs/tutorial` for the finished service and `go test -v ./docs/tutorial` for the checks. Try the requests below without editing the files.
- **Adding routes to an existing server?** Go to [Use an existing Go server](#use-an-existing-go-server) for the integration test and startup sequence.

For a relational API with a typed client, [build a shop from schema to deployment](/docs/learn/shop). This separate tutorial requires a source checkout.

By the end you will have three files. `main.go` creates the app and collection, `trails.go` handles reads and writes for a single ID, and `main_test.go` protects the request contract. The optional `mount_test.go` exercises a second way to host the same application.

## 1. List trails

Create an empty directory for your application. Run all subsequent Go commands in this directory.

```bash
mkdir trail-log
cd trail-log
go mod init example.com/trail-log
go get github.com/nuulabhq/goforest@v0.7.0
```

Save this as `main.go`. The package path ends in `goforest` and its Go package name is `forest`.

```go
package main

import (
	"log"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/nosql"
)

type Trail struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	KM   int    `json:"km"`
}

func newApp() *forest.App {
	app := forest.New(nil)
	trails := nosql.NewCollection[Trail](nosql.NewMemoryStore(), "trails")

	app.Router().GET("/trails", forest.HandleNoBody(func(c *forest.Ctx) ([]Trail, error) {
		return trails.Find(c.Context(), nosql.Query{SortBy: "id"})
	})).Summary("List trails")

	return app
}

func main() {
	if err := newApp().Listen("127.0.0.1:8080"); err != nil {
		log.Fatal(err)
	}
}
```

Run the service in the first terminal. Wait for `forest server started`.

```bash
go mod tidy
go run .
```

In the second terminal, read the collection.

```bash
curl -i http://127.0.0.1:8080/trails
```

**Checkpoint** — Look for `200 OK` and an empty JSON array, `[]`. If the connection fails, check that the first terminal is still running and the port matches the address in `Listen`.

[HandleNoBody](/reference/forest#HandleNoBody) takes a function that needs only the request context. Forest serializes its return value as JSON. Defining the [collection](/reference/nosql#NewCollection) inside `newApp` gives all requests to this app the same store. Creating the store inside the handler would give every request an empty list. Passing `c.Context()` carries request cancellation to backends that support it.

## 2. Save and look up a trail

Stop the process with **Ctrl+C**. Add a second file, `trails.go`, beside `main.go`.

```go
package main

import (
	"errors"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/nosql"
)

type SaveTrail struct {
	ID   string `path:"id" json:"-" validate:"required,min=2"`
	Name string `json:"name" validate:"required,min=3"`
	KM   int    `json:"km" validate:"required,min=1"`
}

type LookupTrail struct {
	ID string `path:"id" validate:"required,min=2"`
}

func addTrailRoutes(r *forest.Router, trails *nosql.Collection[Trail]) {
	r.PUT("/trails/:id", forest.Handle(func(c *forest.Ctx, req SaveTrail) (Trail, error) {
		trail := Trail{ID: req.ID, Name: req.Name, KM: req.KM}
		return trail, trails.Put(c.Context(), req.ID, trail)
	})).Summary("Save a trail").
		Response(400, "Invalid JSON").
		Response(422, "Invalid trail")

	r.GET("/trails/:id", forest.Handle(func(c *forest.Ctx, req LookupTrail) (Trail, error) {
		trail, err := trails.Get(c.Context(), req.ID)
		if errors.Is(err, nosql.ErrNotFound) {
			return Trail{}, forest.NotFound("trail %s not found", req.ID)
		}
		return trail, err
	})).Summary("Look up a trail").
		Response(404, "Trail not found").
		Response(422, "Invalid trail ID")
}
```

In `main.go`, insert this line immediately before `return app`. This registers both routes on the same app and shares the collection with the list handler.

```go
addTrailRoutes(app.Router(), trails)
```

Restart with `go run .`. Go builds both files when you run the package. A request for an unknown trail should now reach the lookup handler.

```bash
curl -i http://127.0.0.1:8080/trails/cedar
```

**Checkpoint** — Expect `404 Not Found` with `{"code":"not_found","message":"trail cedar not found","status":404}`. Translating `nosql.ErrNotFound` with [NotFound](/reference/forest#NotFound) tells the client that this particular trail is missing. Other storage errors pass through to Forest's error handling.

Save the trail, read it back, then list the collection.

```bash
curl -i -X PUT http://127.0.0.1:8080/trails/cedar \
  -H 'Content-Type: application/json' \
  -d '{"name":"Cedar Loop","km":4}'
curl -sS http://127.0.0.1:8080/trails/cedar
curl -sS http://127.0.0.1:8080/trails
```

Both the write and the lookup return `200 OK` with this object.

```json
{"id":"cedar","name":"Cedar Loop","km":4}
```

The final request returns one item. Sending the same `PUT` again replaces the record at key `cedar`, so the list stays the same length.

```json
[{"id":"cedar","name":"Cedar Loop","km":4}]
```

[Handle](/reference/forest#Handle) infers the request and response types from the function. `path:"id"` reads `cedar` from the URL and `json:"-"` excludes the ID from JSON decoding. The stored `Trail` has its own `json:"id"` tag so the response includes the ID. Separating these types lets you choose precisely which fields a caller can change.

## 3. Reject a bad edit

Try shortening the name to one character. Leave the server running so it still has the previous record.

```bash
curl -i -X PUT http://127.0.0.1:8080/trails/cedar \
  -H 'Content-Type: application/json' \
  -d '{"name":"C","km":4}'
```

**Checkpoint** — Expect `422 Unprocessable Entity`. A form can use `details[0].field` to highlight the name input and show the message beside it.

```json
{
  "code": "validation_error",
  "details": [
    {"field":"name","rule":"min","message":"name must be at least 3 characters"}
  ],
  "message": "request validation failed",
  "status": 422
}
```

Run `curl -sS http://127.0.0.1:8080/trails/cedar` again. You should still see `Cedar Loop`. Forest [validates the request](/docs/http-controllers#typed-handlers-binding-amp-validation) before calling your function, so `trails.Put` never sees the bad edit.

Try another failure by sending `{"name":"Cedar Loop","km":-1}`. The numeric minimum applies to the value of `km`. Sending a string for `km` causes `400 Bad Request` during JSON decoding, before validation runs.

## 4. Explore the generated API

In `main.go`, replace the line `app := forest.New(nil)` with the following line.

```go
app := forest.New(nil, forest.WithOpenAPI(forest.OpenAPIConfig{Title: "Trail log"}))
```

Restart with **Ctrl+C** and `go run .`. Restarting clears this memory store. Use the interactive documentation to put the trail back.

1. Open [the local API explorer](http://127.0.0.1:8080/docs) and expand **PUT /trails/{id}**.
2. Set `id` to `cedar` and the JSON body to `{"name":"Cedar Loop","km":4}`. Choose **Send Request**.
3. Expand **GET /trails/{id}**, enter `cedar` and send it. You should see `200` and the same saved trail.

[WithOpenAPI](/reference/forest#WithOpenAPI) also serves the machine-readable [OpenAPI document](http://127.0.0.1:8080/openapi.json). To save a copy, run the following command.

```bash
curl -fsS http://127.0.0.1:8080/openapi.json -o openapi.json
```

**Checkpoint** — Find `/trails/{id}` under `paths`. Its `put` operation has a required path parameter named `id`. The body refers to `components.schemas.SaveTrail`, where `name` has `minLength: 3` and `km` has `minimum: 1`. The route's `Response(422, ...)` adds a description for clients. The `validate` tags enforce the rules at runtime.

## 5. Protect the behavior with a test

Save this as `main_test.go` in the same folder.

```go
package main

import (
	"testing"

	"github.com/nuulabhq/goforest/e2e"
)

func TestTrailLog(t *testing.T) {
	api := e2e.Start(t, newApp())
	const path = "/trails/cedar"

	api.Get("/trails").Do().ExpectOK().ExpectJSONLen("$", 0)
	api.Get(path).Do().ExpectStatus(404).ExpectJSONPath("$.code", "not_found")

	api.Put(path).JSON(map[string]any{"name": "Cedar Loop", "km": 4}).
		Do().ExpectOK().ExpectJSONPath("$.id", "cedar")
	api.Put(path).JSON(map[string]any{"name": "C", "km": 4}).
		Do().ExpectStatus(422).ExpectJSONPath("$.details[0].field", "name")

	api.Get(path).Do().ExpectOK().ExpectJSONPath("$.name", "Cedar Loop")
	api.Get("/trails").Do().ExpectOK().ExpectJSONLen("$", 1).ExpectJSONPath("$[0].km", 4)
}
```

Run the test. The new test import may add dependencies, so tidy the module first.

```bash
go mod tidy
go test -v -count=1 -run '^TestTrailLog$' .
```

Look for `--- PASS: TestTrailLog` and `ok`. [e2e.Start](/reference/e2e#Start) starts a fresh app on an available loopback port and registers cleanup with Go's test runner. The test can run alongside your manual server. It sends real HTTP requests and the final read verifies that a failed write preserved the saved name.

**Try changing a rule** — Change `min=3` to `min=1` on `SaveTrail.Name` and rerun the test. The invalid write now returns `200` where the test expects `422`. Restore `min=3` and check that it passes again.

## Use an existing Go server

Keep your existing `http.Server` and `http.ServeMux`. A Forest app implements `http.Handler`, so you can move one family of routes at a time.

1. Run `go get github.com/nuulabhq/goforest@v0.7.0` in your current Go module. If you're following the tutorial, the dependency is already there.
2. Reuse `Trail`, `newApp` and `trails.go` from steps 1–4 in your server package. Keep your original `main` function and remove the tutorial's `log` import if it goes unused.
3. Register the two patterns below on your mux before accepting traffic. Run [Bootstrap](/reference/forest#App.Bootstrap) once at startup and [Close](/reference/forest#App.Close) after your server has drained its requests. Your existing server owns the listener and shutdown signals.

Here is a complete test for that arrangement. Save it as `mount_test.go` beside the tutorial files. If your server uses another package name, update the `package` declarations to match.

```go
package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/nuulabhq/goforest/e2e"
)

func TestExistingMux(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	app := newApp()
	if err := app.Bootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	mux.Handle("/trails", app)
	mux.Handle("/trails/", app)

	api := e2e.StartHandler(t, mux)
	api.Get("/ping").Do().ExpectNoContent()
	api.Get("/trails").Do().ExpectOK().ExpectJSONLen("$", 0)
	api.Put("/trails/cedar").JSON(map[string]any{"name": "Cedar Loop", "km": 4}).
		Do().ExpectOK()
	api.Get("/trails/cedar").Do().ExpectOK().ExpectJSONPath("$.km", 4)
	api.Get("/docs").Do().ExpectStatus(404)
}
```

```bash
go mod tidy
go test -v -count=1 -run '^TestExistingMux$' .
```

**Checkpoint** — Look for `--- PASS: TestExistingMux`. The original `/ping` still returns `204`. The mux forwards both the exact `/trails` path and the `/trails/` subtree to Forest. It leaves `/docs`, `/openapi.json`, `/health` and `/ready` under your control. To expose the explorer on a development server, register both `mux.Handle("/docs", app)` and `mux.Handle("/openapi.json", app)` if those paths are free.

## When a checkpoint fails

| What you see | What to check |
| --- | --- |
| `bind: address already in use` | Stop the previous tutorial server or change the port in `Listen` and use that port in every URL. |
| `undefined: addTrailRoutes` | Keep `trails.go` beside `main.go` and use `go run .` so Go includes both files. |
| `404` for every trail, even after a write | Check that `addTrailRoutes` runs before `return app`, and use `/trails/cedar` without an `/api` prefix. |
| `400` when saving | Send a complete JSON object with a numeric `km`. Use `-H 'Content-Type: application/json'`. |
| An empty list after restarting | The collection lives in the process. Save another record or choose a [persistent store](/docs/databases-datalakes-nosql). |
| `404` at `/docs` | Check that you restarted after enabling `WithOpenAPI`. If using a mux, check which paths it forwards. |

For other failures, search [Troubleshooting](/docs/troubleshooting) by the message in your terminal.

## Where to take the app next

Extend this same application to [filter and page through trails](/docs/learn/trail-search) and [retain records across restarts](/docs/learn/trail-storage).

- [Add a service and a controller](/docs/getting-started#minimal-app-walkthrough) when another route needs to reuse the same business logic.
- [Study the task service](/examples/starter) to see how an application separates storage from its routes.
- [Test a larger workflow](/examples/04_project_tracker) or explore [the testing guide](/docs/testing-e2e) for assertions, fixtures and real HTTP tests.
