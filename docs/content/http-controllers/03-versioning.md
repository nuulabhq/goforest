# Version an HTTP API

Release a new trail response without breaking existing clients. Keep shared endpoints on both versions and give operational routes stable URLs.

## Decide what a client must change

A distance field originally contained a number in kilometers. The next client needs an explicit unit and value. Changing the same field from a number to an object would break a client that decodes directly into an integer. Give the new representation a separate version while accepting the original format for existing clients.

[WithVersioning](/reference/forest#WithVersioning) controls request routing. [WithVersion](/reference/forest#WithVersion) supplies application metadata. Setting the application version by itself leaves the routing rules unchanged.

## Publish two representations from one lookup

Use one source of truth for the distance in kilometers. Have each route adapt that value to its public response type. Keeping the representations distinct also gives the schema generator a separate component for each version.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest"
)

type Lookup func(context.Context, string) (int, error)
type TrailID struct {
	ID string `path:"id" validate:"required"`
}
type DistanceV1 struct {
	Distance int `json:"distance"`
}
type Measure struct {
	Value int    `json:"value"`
	Unit  string `json:"unit"`
}
type DistanceV2 struct {
	Distance Measure `json:"distance"`
}

func DistanceAPI(lookup Lookup) *forest.App {
	app := forest.New(nil,
		forest.WithGlobalPrefix("/api"),
		forest.WithVersioning(forest.VersioningConfig{Type: forest.VersionURI, DefaultVersion: "1"}),
		forest.WithOpenAPI(forest.OpenAPIConfig{Title: "Trails"}),
	)
	const path = "/trails/:id/distance"
	r := app.Router()
	r.GET(path, forest.Handle(func(c *forest.Ctx, req TrailID) (DistanceV1, error) {
		km, err := lookup(c.Context(), req.ID)
		return DistanceV1{km}, err
	})).Version("1").Deprecated()
	r.GET(path, forest.Handle(func(c *forest.Ctx, req TrailID) (DistanceV2, error) {
		km, err := lookup(c.Context(), req.ID)
		return DistanceV2{Measure{km, "km"}}, err
	})).Version("2")
	return app
}
```

With the application running, compare the two representations for the same record.

```bash
curl -sS http://127.0.0.1:8080/api/v1/trails/cedar/distance
curl -sS http://127.0.0.1:8080/api/v2/trails/cedar/distance
```

A four-kilometer trail produces `{"distance":4}` and `{"distance":{"value":4,"unit":"km"}}` respectively. `Deprecated` adds documentation metadata and leaves the first operation available. Both routes still depend on the same storage lookup. That lets you move consumers gradually while keeping the database migration independent of the API release.

If a resource has identical semantics in both versions, register it once with `.Versions("1", "2")`. Use `.Version(forest.VersionNeutral)` for routes that need a stable unversioned address.

## Choose a selector

| Strategy | Example request | Configuration |
| --- | --- | --- |
| URI | `GET /api/v2/distance` | `VersionURI`, optional `Prefix` |
| Header | `GET /api/distance` with `X-API-Version: 2` | `VersionHeader`, optional `Header` |
| Media type | `Accept: application/json;v=2` | `VersionMediaType`, optional `MediaTypeKey` |
| Custom | A value derived from the request | `VersionCustom` with `Extractor func(*http.Request) string` |

A header keeps the URL stable but introduces another request attribute that shared caches must distinguish. Preserve that selector in clients, gateway configuration and integration tests. For a header-based contract, test the old client with no header alongside the new one.

```go
api.Get("/api/distance").Header("X-API-Version", "2").Do().
	ExpectOK().ExpectJSONPath("$.distance.unit", "km")
```

This request assumes the application has switched to `VersionHeader`. In a versioned route list, an exact requested version wins. A neutral entry can serve as a fallback, followed by an unversioned entry. With no selected version and only one candidate, Forest can choose that candidate. Test unsupported versions explicitly. An unmatched URI typically yields `404`. An existing path with no selectable handler can return `405`.

## Plan a migration

Suppose an earlier release served `/api/distance` before URI versioning was enabled. Record the current response in a compatibility test before moving it. If existing clients still need the original URL, keep an explicit neutral handler for that path while the two versioned handlers run. Test all three URLs during the transition. Decide which usage measurement would let you remove the alias, and define a fallback deployment that can still read any records written by the new handler.

1. Keep the first contract under test with the exact fields its clients use. An HTTP success alone does not guarantee decoding still works.
2. Make the new handler convert the same underlying business result into a second response type. Share service logic where the rules are unchanged.
3. Document the old operation with [Deprecated](/reference/forest#RouteBuilder.Deprecated). This adds OpenAPI metadata and leaves the route callable.
4. Count requests by version before removing the old handler. Include neutral routes and health checks in the deployment smoke test.

URI versions yield separate paths in [OpenAPI](/docs/http-controllers/openapi). Header variants share a path and method, so inspect the generated document before promising that both shapes are represented independently. Run `go test . -run 'TestHTTPVersioningNeutralMultiAndGlobalPrefixOrder|TestHTTPHeaderVersioningMultiAndNeutral'` in the Forest checkout.

## Map both versions under a global prefix

Save as `versions_test.go` and run `go test -v versions_test.go`. This approach keeps both representations in one service while each has its own URI. New clients can migrate independently.

```go
package example_test

import (
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
)

func TestDistanceVersions(t *testing.T) {
	app := forest.New(nil,
		forest.WithGlobalPrefix("/api"),
		forest.WithVersioning(forest.VersioningConfig{
			Type: forest.VersionURI, DefaultVersion: "1",
		}),
	)
	r := app.Router()
	r.GET("/distance", func(c *forest.Ctx) error {
		return c.OK(map[string]int{"distance": 4})
	}).Version("1").Deprecated()
	r.GET("/distance", func(c *forest.Ctx) error {
		return c.OK(map[string]any{
			"distance": map[string]any{"value": 4, "unit": "km"},
		})
	}).Version("2")
	r.GET("/regions", func(c *forest.Ctx) error {
		return c.OK([]string{"north"})
	}).Versions("1", "2")
	r.GET("/status", func(c *forest.Ctx) error {
		return c.OK(map[string]bool{"ok": true})
	}).Version(forest.VersionNeutral)
	r.GET("/legacy", func(c *forest.Ctx) error {
		return c.NoContent()
	})

	api := e2e.Start(t, app)
	api.Get("/api/v1/distance").Do().ExpectOK().ExpectJSONPath("$.distance", 4)
	api.Get("/api/v2/distance").Do().ExpectOK().ExpectJSONPath("$.distance.unit", "km")
	for _, version := range []string{"v1", "v2"} {
		api.Get("/api/"+version+"/regions").Do().ExpectOK().ExpectJSONPath("$[0]", "north")
	}
	api.Get("/api/status").Do().ExpectOK()
	api.Get("/api/v1/status").Do().ExpectStatus(404)
	api.Get("/api/v1/legacy").Do().ExpectNoContent()
	api.Get("/api/legacy").Do().ExpectStatus(404)
	api.Get("/health").Do().ExpectOK()
}
```

With URI routing the global prefix comes first, followed by the version segment and then the route path. Prefix `v` is the default. Pass `"2"` to `Version` so the path becomes `v2`. Passing `"v2"` with that default would produce `vv2`.

`DefaultVersion` gives untagged application routes a version during initialization. It does not create a second alias at the old URL. A neutral route retains the global application prefix but omits the version segment. Built-in health routes remain at the root.
