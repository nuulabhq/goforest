# Model a table and build a query

Translate a park's trail listing into Go types, inspect the generated PostgreSQL query and check which fields can leave your service.

## Decide what a row means

A ranger can archive a trail without removing its inspection history. Use `orm.SoftDeleteModel` for an integer ID, timestamps and a nullable deletion timestamp. Use `orm.Model` when you only want identity and timestamps. An existing schema with its own primary key can use a plain struct with a field tagged `orm:"primaryKey"`.

There are three names to keep straight. The Go field below is `Park`, the SQL column is `park_code`, and the JSON key is `park`. A JSON tag controls serialization. Use `orm:"column:..."` to map the database name. An explicit `TableName` method helps when adopting an existing table.

## Build the list your API returns

The endpoint accepts a search term and a park chosen from the caller's memberships. Build a new query for every call. Forest's builder methods modify the receiver. Reusing one global builder would accumulate a previous request's filters, limits and ordering. The repository itself can be shared.

```go
package example

import (
	"context"
	"strings"

	"github.com/nuulabhq/goforest/orm"
)

type Trail struct {
	orm.SoftDeleteModel
	Park         string `orm:"column:park_code,notNull,index" json:"park"`
	Name         string `orm:"notNull"`
	InternalNote string `orm:"column:internal_note" json:"-"`
}

func (Trail) TableName() string { return "park_trails" }

type TrailCard struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func SearchTrails(ctx context.Context, trails *orm.Repository[Trail], parkCode, term string) ([]TrailCard, error) {
	byPark := orm.Column[string]("park_code")
	byName := orm.Column[string]("name")
	q := trails.Query().Select("id", "name").Filter(byPark.Eq(parkCode))
	if text := strings.TrimSpace(term); text != "" {
		q.Filter(byName.ILike("%" + text + "%"))
	}
	rows, err := q.OrderByExpr(byName.Asc()).OrderBy("id", orm.Asc).Limit(25).All(ctx)
	if err != nil {
		return nil, err
	}
	cards := make([]TrailCard, 0, len(rows))
	for _, row := range rows {
		cards = append(cards, TrailCard{ID: row.ID, Name: row.Name})
	}
	return cards, nil
}
```

In a handler that already resolved the park, use `SearchTrails(c.Context(), repo, park.Code, c.Query("q"))`. The result contains at most 25 cards. An empty search returns the park's first page ordered by name and then by ID. A search for `ridge` matches `North Ridge`. This example accepts SQL pattern semantics, so `%` and `_` in a search also act as wildcards. For an exact code lookup, use `Eq`.

The two projection choices serve different purposes. [Select](/reference/orm#QueryBuilder.Select) fixes the complete list of fetched fields. [Omit](/reference/orm#QueryBuilder.Omit) removes fields from the model's default projection. An explicit select list takes priority over omissions. Return a separate response type when a public contract should remain stable across model changes.

## Adapt the mapping to an existing table

| Need | Model declaration | Effect |
| --- | --- | --- |
| Database-owned computed value | `orm:"readonly"` | Entity writes leave the field alone. Select it when the value is needed. |
| Application-only display field | `orm:"-"` | Schema discovery skips the field. |
| Nullable inspection time | `*time.Time` | A database null is distinct from a zero timestamp. |
| Flexible metadata | `map[string]any` with `orm:"json"` | Marshal the map on writes and decode it when scanning. |
| Stable public response name | `json:"park"` | Affects JSON serialization independently of SQL naming. |

Use [SchemaFor](/reference/orm#SchemaFor) to inspect the discovered columns before changing a migration. The metadata is cached by Go type, so treat it as shared read-only data. If the schema changes, follow the [migration guide](/docs/orm-data/migrations). For inserts and updates, continue to [repository CRUD](/docs/orm-data/crud).

## Verify the SQL before opening a connection

In a module using Forest, save `trails_test.go` and run `go test -v trails_test.go`. This exercise uses the query compiler. The nil executor is sufficient for `ToSQL`. Executing a query requires a real executor.

```go
package example_test

import (
    "reflect"
    "strings"
    "testing"

    "github.com/nuulabhq/goforest/orm"
)

type Trail struct {
    orm.SoftDeleteModel
    Park string `orm:"column:park_code,notNull,index" json:"park"`
    Name string `orm:"notNull"`
    InternalNote string `orm:"column:internal_note" json:"-"`
}

func (Trail) TableName() string { return "park_trails" }

func TestTrailListing(t *testing.T) {
    db := orm.New(nil, orm.PostgresDialect{})
    park := orm.Column[string]("park_code")
    id := orm.Column[int64]("id")
    sql, args := orm.Query[Trail](db).
        Omit("internal_note").
        Filter(park.Eq("cedar"), id.Gt(41)).
        OrderByExpr(id.Asc()).Limit(10).ToSQL()

    t.Log(sql, args)
    for _, part := range []string{"park_trails", "deleted_at", "IS NULL", "$1", "$2", "LIMIT $3"} {
        if !strings.Contains(sql, part) {
            t.Fatalf("missing %s in %s", part, sql)
        }
    }
    if strings.Contains(sql, "internal_note") || strings.Contains(sql, "cedar") ||
        !reflect.DeepEqual(args, []any{"cedar", int64(41), 10}) {
        t.Fatalf("unexpected query %s with %v", sql, args)
    }
}
```

Look for `"park_code" = $1` and `"id" > $2`. The first argument is a string, the second is an int64 and the third is the limit. The deletion predicate comes from the embedded model. The query does not fetch the note even though the Go type has a field for it. For a public API with a fixed response shape, select the columns explicitly and map each row to a response type. That way adding a field to a migration cannot silently change an endpoint.

## Turn this into a repository operation

Inject a configured [engine](/reference/orm#Engine) into the repository. Start a fresh builder for each request. End the chain with `All(ctx)` instead of `ToSQL()` and return its error to the caller. If you need to reuse the park constraint, implement a scope.

```go
func inPark(code string) orm.Scope[Trail] {
    return func(q *orm.QueryBuilder[Trail]) *orm.QueryBuilder[Trail] {
        return q.WhereEq("park_code", code)
    }
}
```

Apply it with `orm.Query[Trail](db).Scopes(inPark(code))`. Resolve the permitted park from the application context. Query values can be bound as arguments. Identifiers such as order columns belong in a small mapping from UI options to known columns. A string inside `Column[int64]` can still contain a typo even though Go checks the type of the value.

## Investigate missing rows

Check the generated table name and bound arguments first. If a record is visible in a database console, inspect its deletion timestamp and confirm the console uses the same database and schema. If only recent changes are missing, check [read routing](/docs/orm-data/transactions). Use [cursor pagination](/docs/orm-data/pagination) to make the ten-row limit navigable. The package test `go test ./orm -run TestDrizzleTypeSafeExpressionsAndDialects -v` compares placeholder and case-insensitive search behavior across dialects.
