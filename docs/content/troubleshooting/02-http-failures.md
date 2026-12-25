# Trace a 404 or 422 to its source

Use three requests against one controller to separate route selection, input validation and application behavior.

## Capture the exact failing request

Record the method, complete path, host, response status and response body. Include the selected API version and any proxy path rewrite. Strip tokens and private data from the reproduction. Check that the process listening on this port is the intended service. In a local setup, the Nuxt documentation and the application's generated OpenAPI page may both answer `/docs`.

A 404 can come from a missing route or from business logic looking up a missing record. A 422 from Forest's typed handler usually contains the field and validation rule. Check whether the application function actually ran before changing the route or database.

## Compare a failing path with a working one

This small service gives the API a global prefix and binds the route parameter to the same name used in the struct tag. Save it as `main.go` in a clean [Go module](/docs/getting-started/install).

```go
package main

import (
	"log"

	"github.com/nuulabhq/goforest"
)

type Lookup struct {
	Slug string `path:"slug" validate:"required,min=3"`
}

func main() {
	parks := forest.NewModule("parks").Controllers(forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/parks/:slug", forest.Handle(func(c *forest.Ctx, req Lookup) (string, error) {
			log.Print("lookup reached")
			return req.Slug, nil
		}))
	}))
	app := forest.New([]*forest.Module{parks}, forest.WithGlobalPrefix("/api"))
	if err := app.Listen("127.0.0.1:8080"); err != nil {
		log.Fatal(err)
	}
}
```

Run `go mod tidy` and `go run .`. Keep the server log visible while issuing the requests.

```bash
curl -i http://127.0.0.1:8080/parks/cedar
curl -i http://127.0.0.1:8080/api/parks/c
curl -i http://127.0.0.1:8080/api/parks/cedar
```

| Response | Where the request stopped | What to change |
| --- | --- | --- |
| 404 | No matching route | Include the global prefix in the URL |
| 422 with a `min` rule | Input validation | Supply a slug of at least three characters |
| 200 with `"cedar"` | The handler ran | Expect one `lookup reached` line across all three requests |

In an existing deployment, a 404 **with** the handler log means the path did match. Inspect the record lookup and tenant filter before changing the router.

## Measure handler calls

Save `routes_test.go` and run `go test -v routes_test.go`. This uses the test harness to dispatch requests without binding a port. The controller increments a counter only when its typed callback runs.

```go
package example_test

import (
    "testing"

    "github.com/nuulabhq/goforest"
    foresttest "github.com/nuulabhq/goforest/testing"
)

type Lookup struct {
    Slug string `path:"slug" validate:"required,min=3"`
}
type Reply struct { Slug string `json:"slug"` }

func TestWhereDidTheRequestStop(t *testing.T) {
    calls := 0
    module := forest.NewModule("parks").Controllers(forest.ControllerFunc(func(r *forest.Router) {
        r.GET("/parks/:slug", forest.Handle(func(c *forest.Ctx, req Lookup) (Reply, error) {
            calls++
            return Reply{Slug: req.Slug}, nil
        }))
    }))
    app := foresttest.New(t, []*forest.Module{module}, forest.WithGlobalPrefix("/api"))
    app.Start()
    app.Get("/parks/cedar").Do().ExpectStatus(404)
    app.Get("/api/parks/c").Do().ExpectStatus(422).ExpectBodyContains("validation_error")
    if calls != 0 { t.Fatal("an invalid request reached the handler") }

    var reply Reply
    app.Get("/api/parks/cedar").Do().ExpectStatus(200).DecodeJSON(&reply)
    if calls != 1 || reply.Slug != "cedar" { t.Fatal(calls, reply) }
}
```

The first request misses the application prefix. The second matches the route, binds `c` to `Slug` and fails the minimum-length check. Only the last request reaches the callback. Try changing the binding tag to `path:"id"`. The router still captures `slug`, but the input no longer reads it. The final request now fails validation.

## Reconstruct the public path

Collect the global prefix, versioning strategy, controller prefix and route literal. Compare them with the [versioning guide](/docs/http-controllers/versioning). A header-selected version will not be visible in a copied URL. A static [CLI scan](/docs/cli-deployment/development) reports literal method calls. Check your running application's OpenAPI output and use a request with the intended method and headers.

## Compare the in-process and deployed results

If the harness succeeds, try the same request directly against a test instance, then through the public proxy. The first change in status narrows the search. A proxy might remove `/api` before forwarding or send the request to an older deployment. If the route and callback both run, investigate the specific record or caller visibility rules before changing public paths. Add a test for the missing-record branch with an otherwise valid slug.
