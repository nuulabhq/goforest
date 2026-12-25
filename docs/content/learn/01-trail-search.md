# Filter and page through trails

Extend the trail log with an exact name filter and predictable pages. Keep the response shape clients already use and distinguish invalid query parameters from an empty result.

## Define what a page means

Start with a copy of the [trail log](/learn) containing `main.go`, `trails.go` and `main_test.go`. If you are in a Forest checkout, copy those three files from `docs/tutorial` into your own module. The checkout also includes checks that compare the tutorial source with the published guide. Those checks belong with the original files.

The current `GET /trails` returns every saved trail, ordered by its ID. Keep that ordering and the top-level JSON array. Add three optional query parameters.

| Parameter | Default | Meaning |
| --- | --- | --- |
| `name` | Empty | Match this exact display name. Empty includes every name. |
| `limit` | 10 | Return between 1 and 100 rows per page. |
| `offset` | 0 | Skip this many matching rows, starting at zero. |

The default page size changes what a caller sees once there are more than ten trails. If an existing client relies on receiving all rows, update that client to keep requesting pages or introduce a [versioned endpoint](/docs/http-controllers/versioning) first.

## Replace the list handler

Delete the original `app.Router().GET("/trails", ...)` registration, including its `.Summary(...)`. Replace it with `addListRoute(app.Router(), trails)`. Leave `addTrailRoutes` in place for the individual trail operations.

Paste this block below the existing declarations in `trails.go`. That file already imports Forest and `nosql`. Keep your original `Trail` type.

```go
type ListTrails struct {
	Name   string `query:"name"`
	Limit  int    `query:"limit" default:"10" validate:"required,min=1,max=100"`
	Offset int    `query:"offset" validate:"min=0"`
}

func addListRoute(r *forest.Router, trails *nosql.Collection[Trail]) {
	r.GET("/trails", forest.Handle(func(c *forest.Ctx, req ListTrails) ([]Trail, error) {
		q := nosql.Query{SortBy: "id", Limit: req.Limit, Offset: req.Offset}
		if req.Name != "" {
			q.Filter = map[string]any{"name": req.Name}
		}
		return trails.Find(c.Context(), q)
	})).Summary("List trails").
		Response(400, "Invalid query parameter").
		Response(422, "Page outside allowed range")
}
```

For `GET /trails?name=North%20Loop&limit=1&offset=1` the handler selects exact matches, orders those matches by ID, skips the first and returns at most one item. Filtering after pagination would lose matches that belong on later pages.

## Check the filter independently

The following standalone test includes the types and handler so you can also run it outside the tutorial.

```go
package example_test

import (
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
	"github.com/nuulabhq/goforest/nosql"
)

type Trail struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	KM   int    `json:"km"`
}

type ListTrails struct {
	Name   string `query:"name"`
	Limit  int    `query:"limit" default:"10" validate:"required,min=1,max=100"`
	Offset int    `query:"offset" validate:"min=0"`
}

func addListRoute(r *forest.Router, trails *nosql.Collection[Trail]) {
	r.GET("/trails", forest.Handle(func(c *forest.Ctx, req ListTrails) ([]Trail, error) {
		q := nosql.Query{SortBy: "id", Limit: req.Limit, Offset: req.Offset}
		if req.Name != "" {
			q.Filter = map[string]any{"name": req.Name}
		}
		return trails.Find(c.Context(), q)
	})).Summary("List trails").
		Response(400, "Invalid query parameter").
		Response(422, "Page outside allowed range")
}

func TestListTrails(t *testing.T) {
	trails := nosql.NewCollection[Trail](nosql.NewMemoryStore(), "trails")
	for _, trail := range []Trail{
		{"pine", "North Loop", 4},
		{"birch", "South Loop", 6},
		{"ash", "North Loop", 7},
	} {
		if err := trails.Put(t.Context(), trail.ID, trail); err != nil {
			t.Fatal(err)
		}
	}
	app := forest.New(nil)
	addListRoute(app.Router(), trails)
	api := e2e.Start(t, app)
	api.Get("/trails").Do().ExpectOK().ExpectJSONLen("$", 3).
		ExpectJSONPath("$[0].id", "ash")
	page := func(offset string) *e2e.Response {
		return api.Get("/trails").Query("name", "North Loop").
			Query("limit", "1").Query("offset", offset).Do()
	}
	page("0").ExpectOK().ExpectJSONLen("$", 1).ExpectJSONPath("$[0].id", "ash")
	page("1").ExpectOK().ExpectJSONLen("$", 1).ExpectJSONPath("$[0].id", "pine")
	page("2").ExpectOK().ExpectJSONLen("$", 0)
	page("-1").ExpectStatus(422)
	api.Get("/trails").Query("limit", "0").Do().ExpectStatus(422)
	api.Get("/trails").Query("limit", "101").Do().ExpectStatus(422)
	api.Get("/trails").Query("limit", "many").Do().ExpectStatus(400)
}
```

Save the full example as `search_test.go` in a separate directory and run `go test -count=5 search_test.go`. To keep the test in your application, use `package main`, the same four imports and just `TestListTrails`. Run `go test ./...` to confirm the original save and lookup operations still work.

## Read the boundary cases

The test inserts `pine` first but expects `ash` first. That catches code that relies on insertion or map iteration order. It also puts `birch` between the two matching IDs. The second filtered page must contain `pine`. If it comes back empty, look for code that slices a page before applying the filter.

Forest applies the `default` when the query key is absent. A value of `limit=` is present and fails integer conversion with 400. The value `0` parses successfully, then fails the required check with 422. That rule matters because optional zero values skip the other validation rules, and a zero limit in [nosql.Query](/reference/nosql#Query) means unlimited results in the memory store.

## Try it from a terminal

With `go run .` running, save a record through the original endpoint and ask for a page. `--data-urlencode` preserves the space in the name.

```bash
curl -sS -X PUT http://127.0.0.1:8080/trails/ash \
  -H 'Content-Type: application/json' -d '{"name":"North Loop","km":7}'
curl -sS -G http://127.0.0.1:8080/trails \
  --data-urlencode 'name=North Loop' --data 'limit=1'
```

Expect `[{"id":"ash","name":"North Loop","km":7}]` on a fresh server. The memory and Redis adapters compare the formatted values of the JSON fields and sort them as strings. An ID of `10` sorts before `2`. An insertion between page requests can shift later offsets. For a busy catalog, choose an indexed backend with a stable cursor before promising exhaustive traversal. Next, [share the collection across restarts](/docs/learn/trail-storage).
