# Match routes and controllers

Turn a catalog controller into predictable public URLs. Verify that literal paths, parameters and wildcard paths reach the intended handlers even when they share a prefix.

## Write the public paths first

A client needs three ways to inspect trails. It can fetch the featured trail, look up a trail by ID, or read a map asset stored under a trail. Start with those operations as client-visible paths.

| Request | Expected selection |
| --- | --- |
| `GET /api/parks/trails/featured` | The specially curated feature |
| `GET /api/parks/trails/cedar` | The trail whose ID is `cedar` |
| `GET /api/parks/trails/cedar/maps/winter/north.svg` | The asset `winter/north.svg` for `cedar` |
| `DELETE /api/parks/trails/cedar` | `405` with the allowed method |
| `GET /api/parks/missing` | `404` because no route matches |

The API prefix belongs to the application. The module chooses the park namespace, and the controller owns trails. Keeping those segments separate lets the application move the entire feature without editing every route.

## Give the controller a repository

Keep routing and error translation in one place. Pass a store that can find a normal trail and select a featured trail. Both methods return `ErrMissing` for unknown records. The method handling the lookup can share the same response writer as the featured endpoint.

```go
package example

import (
	"context"
	"errors"

	"github.com/nuulabhq/goforest"
)

type Trail struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

var ErrMissing = errors.New("missing trail")

type Store interface {
	ByID(context.Context, string) (Trail, error)
	Featured(context.Context) (Trail, error)
}
type Controller struct{ store Store }

func (Controller) Prefix() string { return "/trails" }

func writeTrail(c *forest.Ctx, trail Trail, err error) error {
	if errors.Is(err, ErrMissing) {
		return forest.NotFound("unknown trail")
	}
	if err != nil {
		return err
	}
	return c.OK(trail)
}

func (ctrl Controller) Routes(r *forest.Router) {
	r.GET("/:id", func(c *forest.Ctx) error {
		trail, err := ctrl.store.ByID(c.Context(), c.Param("id"))
		return writeTrail(c, trail, err)
	})
	r.GET("/featured", func(c *forest.Ctx) error {
		trail, err := ctrl.store.Featured(c.Context())
		return writeTrail(c, trail, err)
	})
}

func Application(store Store) *forest.App {
	parks := forest.NewModule("parks").Prefix("/parks").Controllers(Controller{store})
	return forest.New([]*forest.Module{parks}, forest.WithGlobalPrefix("/api"))
}
```

Pass the resulting application to `Listen` or mount it on an [existing HTTP server](/docs/learn#use-an-existing-go-server). A lookup for `/api/parks/trails/featured` calls `Featured`. Reserve that literal name in your ID generator or put lookups under `/by-id/:id` if a valid record could use it.

For a collection of map assets, add a group inside `Routes`. Here `serveMap` is an application handler that uses both `c.Param("id")` and `c.Param("file")` to locate an authorized asset.

```go
maps := r.Group("/:id/maps")
maps.Guards(canReadMaps)
maps.GET("/*file", serveMap)
```

Register the guard before the group's endpoints. Validate the captured file key against the trail's asset registry and pass the resulting storage key to the download service.

## Understand how a match is selected

Forest indexes paths by segment. At each level it tries a static segment, a parameter and finally a wildcard. The `:id` and `{id}` forms both describe one parameter. In v0.6.0 the selected route supplies the parameter names. A GET on `/files/:account/*path` and a POST on `/files/:team/*object` can use different names. On v0.5.0, use consistent names for shared segments.

An asterisk captures the remaining path, so place it at the end. A wildcard may also match an empty remainder. Validate the resulting asset identifier before looking up a stored file. In this example the handler only echoes it, making the routing test independent of the storage implementation.

An explicit `HEAD` handler takes precedence. In its absence Forest can fall back to the matching `GET` route. If a GET operation performs expensive work, add a lightweight HEAD handler when callers only need metadata.

Two registrations for the same method, path pattern and version signature can replace one another in the dispatch index. Avoid relying on registration order to express business rules. Use [versioning](/docs/http-controllers/versioning) for distinct contracts and a guard for access policy.

## Choose the registration style

- [Router.Group](/reference/forest#Router.Group) clones the parent configuration at group creation. Register shared middleware and guards before creating the group.
- [ControllerFunc](/reference/forest#ControllerFunc) adapts a function when you want a module to own routes but the controller needs no fields.
- [Router.Add](/reference/forest#Router.Add) also accepts a standard `http.Handler`. This is useful when moving a single operation from an existing mux.
- [Handle](/reference/forest#Handle) adds typed binding, validation and response metadata. Use it when documenting a public operation with [OpenAPI](/docs/http-controllers/openapi).
- [HandleJSON](/docs/http-controllers/validation#require-one-json-value) requires a complete JSON body. Attach a guard to check credentials before decoding.

## Read path values in a standard handler

In v0.6.0, Forest sets `r.PathValue` before middleware and guards run. You can mount an ordinary Go handler directly. It keeps working if you add another group or change the prefix.

```go
// Requires Forest after v0.5.0.
package example

import (
	"net/http"

	"github.com/nuulabhq/goforest"
)

func MountMaps(router *forest.Router) {
	router.GET("/maps/{region}/*asset", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(r.PathValue("region") + "/" + r.PathValue("asset")))
	})
}
```

For `GET /maps/pine/winter/north.svg`, the two values are `pine` and `winter/north.svg`. The same captures are available through `c.Param` in a Forest handler. To restrict a region to its members, [check the session against the route](/docs/security-auth/authorization#isolate-tenant-data).

## Locate a missing route

A useful diagnostic is to call the controller once in a small test app and once through the complete application module. If the small test passes, compare the global prefix, module prefix and group path in the larger app. Check whether a route guard is returning an error that looks like a missing record. A response with a domain-specific message such as `trail cedar not found` tells you that dispatch already succeeded. Look at the storage key before changing the router.

Inspect `app.Routes()` after initialization to see the final HTTP paths. `forest routes` scans source declarations and can show local patterns before prefixes are applied. A `404` usually warrants checking the assembled URL, registration and API version. For a `405` inspect `Allow` and any version selector the client sent.

Run `go test . -run TestAppModulesDIValidationAndOpenAPI`. For a complete service with dependency injection see [the starter application](/examples/starter).

## Test the composed controller

Save as `routes_test.go` and run `go test -v routes_test.go`. The parameter route is registered first on purpose. The more specific static route should still win for `featured`.

```go
package example_test

import (
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
)

type Trails struct{}

func (Trails) Prefix() string { return "/trails" }

func (Trails) Routes(r *forest.Router) {
	r.GET("/:id", func(c *forest.Ctx) error {
		return c.OK(map[string]string{"id": c.Param("id")})
	})
	r.GET("/featured", func(c *forest.Ctx) error {
		return c.OK(map[string]string{"id": "staff-pick"})
	})
	maps := r.Group("/:id/maps")
	maps.GET("/*file", func(c *forest.Ctx) error {
		return c.OK(map[string]string{
			"id":   c.Param("id"),
			"file": c.Param("file"),
		})
	})
}

func TestTrailRoutes(t *testing.T) {
	parks := forest.NewModule("parks").Prefix("/parks").Controllers(Trails{})
	app := forest.New([]*forest.Module{parks}, forest.WithGlobalPrefix("/api"))
	api := e2e.Start(t, app)
	const root = "/api/parks/trails"
	api.Get(root+"/featured").Do().ExpectOK().ExpectJSONPath("$.id", "staff-pick")
	api.Get(root+"/cedar").Do().ExpectOK().ExpectJSONPath("$.id", "cedar")
	api.Get(root+"/cedar/maps/winter/north.svg").Do().ExpectOK().
		ExpectJSONPath("$.id", "cedar").
		ExpectJSONPath("$.file", "winter/north.svg")
	api.Delete(root+"/cedar").Do().ExpectStatus(405).ExpectHeader("Allow", "GET")
	api.Get("/api/parks/missing").Do().ExpectStatus(404)
}
```

The first response contains `staff-pick`, so the literal segment won. Try moving the literal route above the parameter declaration. The requests should produce the same results.
