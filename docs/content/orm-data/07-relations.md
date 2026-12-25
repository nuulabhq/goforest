# Preload relations without N+1 queries

Load several parks and their trails in two queries. Keep the keys needed to assemble each result and detect a regression in query count.

## Trace the association

The API returns a list of parks. Each park owns many trails. A loop that first reads the parks and then queries trails inside the loop makes 101 calls for 100 parks. With a batched preload, Forest collects the park IDs and fetches the matching trails in one additional query. It attaches each trail to the park whose ID equals its `park_id`.

The name passed to `PreloadWith` is a Go field name, `Trails`. The key inside the tag is a database column name, `park_id`. Keep the primary key in the parent projection. A parent without its ID cannot be matched reliably to a child row.

```mermaid
erDiagram
    parks ||--o{ trails : contains
    parks {
        bigint id PK
        text name
    }
    trails {
        bigint id PK
        bigint park_id FK
        text name
        boolean open
    }
```

Read the diagram from the top down. Each trail belongs to one park. A park can have zero or many trails. The first query loads `parks.id` and the second uses those values to filter `trails.park_id`.

## Build a directory with filtered children

The park listing should include parks without any open trails. Return every selected parent and filter only the child query. The `hasMany` field describes how to load related records. The `fk` tag on the child separately declares the database constraint used by DDL generation.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest/orm"
)

type Park struct {
	orm.Model
	Name   string
	Trails []Trail `orm:"hasMany,foreignKey:park_id"`
}

type Trail struct {
	orm.Model
	ParkID int64 `orm:"index,notNull,fk:parks(id)"`
	Name   string
	Open   bool
	Park   *Park `orm:"belongsTo,foreignKey:park_id" json:"-"`
}

func Directory(ctx context.Context, engine *orm.Engine) ([]Park, error) {
	return orm.Query[Park](engine).
		Select("id", "name").OrderBy("id", orm.Asc).Limit(30).
		PreloadWith("Trails",
			orm.PreloadSelect("id", "park_id", "name", "open"),
			orm.PreloadFilter(orm.Column[bool]("open").Eq(true)),
			orm.PreloadOrderBy("name", orm.Asc),
		).All(ctx)
}

func TrailDetail(ctx context.Context, engine *orm.Engine, id int64) (*Trail, error) {
	return orm.Query[Trail](engine).WhereEq("id", id).Preload("Park").First(ctx)
}
```

Use `Directory` for the index page and `TrailDetail` for one selected trail. The reverse lookup keeps the foreign key on the trail. The example hides the back-reference in JSON so API response construction can explicitly choose how much of the park to expose.

## Choose a relation shape

| Relation | Go field on the parent | Required mapping |
| --- | --- | --- |
| One park has many trails | `Trails []Trail` | `hasMany,foreignKey:park_id` on the parent, with `park_id` on each trail |
| One trail belongs to one park | `Park *Park` | `belongsTo,foreignKey:park_id` on the trail |
| One park has one office | `Office *Office` | `hasOne,foreignKey:park_id` plus a unique constraint on the office's park key |
| Many trails share tags | `Tags []Tag` | `manyToMany,joinTable:trail_tags,foreignKey:trail_id,joinKey:tag_id` |

For many-to-many reads, create the join table explicitly with a unique pair of keys. Forest reads the links and then the matching targets. Inserting a trail while its `Tags` slice is populated does not persist these links. Write the trail and its link records inside one [transaction](/docs/orm-data/transactions). A nested read such as `Preload("Trails.Tags")` adds further work for the next relation, so budget for each level and check the count with the fixture below.

## Assert query count and ownership together

Save `preload_test.go` and run `go test -v preload_test.go` in your module. The fixture returns trails in the reverse of park order. This is intentional. A test checking only the first trail name or total number of trails could overlook a join that relies on result order.

```go
package example_test

import (
    "context"
    "strings"
    "testing"

    "github.com/nuulabhq/goforest/datalake"
    "github.com/nuulabhq/goforest/orm"
)

type Park struct {
    ID int64 `orm:"primaryKey"`
    Trails []Trail `orm:"hasMany:Trail,foreignKey:park_id"`
}
type Trail struct {
    ID int64 `orm:"primaryKey"`
    ParkID int64 `orm:"column:park_id"`
    Name string
}

type records struct { orm.Executor }

func (records) Query(_ context.Context, query string, args ...any) (orm.Rows, error) {
    if strings.Contains(query, `FROM "parks"`) {
        return datalake.NewResultSet([]string{"id"}, [][]any{{int64(1)}, {int64(2)}}), nil
    }
    return datalake.NewResultSet([]string{"park_id", "name"}, [][]any{
        {int64(2), "Birch"}, {int64(1), "Cedar"},
    }), nil
}

func TestParks(t *testing.T) {
    db := orm.New(records{}, orm.PostgresDialect{}).Use(
        orm.BudgetMiddleware(orm.BudgetConfig{MaxQueriesPerContext: 2, Strict: true}),
    )
    ctx, tracker := orm.WithQueryBudget(t.Context())
    parks, err := orm.Query[Park](db).
        PreloadWith("Trails", orm.PreloadSelect("name")).All(ctx)
    if err != nil { t.Fatal(err) }
    if len(parks) != 2 || tracker.Count() != 2 {
        t.Fatal(parks, tracker.Count())
    }
    for i, want := range []string{"Cedar", "Birch"} {
        if len(parks[i].Trails) != 1 || parks[i].Trails[0].Name != want {
            t.Fatal(parks)
        }
    }
}
```

Reduce `MaxQueriesPerContext` to one. The parent query now uses the entire allowance and the child query fails. Installing [BudgetMiddleware](/reference/orm#BudgetMiddleware) configures the policy. Calling [WithQueryBudget](/reference/orm#WithQueryBudget) once per request provides the shared counter. Pass the resulting context through every repository call.

## Specify which children to load

Use `PreloadSelect` to project a small set of fields. For a simple has-many relation the loader retains the target join key. With nested preloads it can fetch a wider set to support the next association. Apply `PreloadFilter` for conditions on the child and `PreloadOrderBy` for stable ordering. A child filter does not turn the parent query into an inner join. A park can still appear with no matching trails.

**A preload limit applies to the whole child query.** Limiting the batch to three does not guarantee three trails for every park. For a per-park leaderboard, express the partition and rank in the database or use a purpose-built read model. Confirm the query plan with representative data.

## Diagnose an empty association

Look at the selected keys, the column named by `foreignKey`, and any child filters. Confirm the query actually executed. The [stream iterator](/docs/orm-data/pagination) maps individual rows and does not run the batched preload pass from `All`. For a large export, process bounded parent pages with `All` if you need those associations. Run `go test ./orm -run 'TestNestedPreload|TestPreloadWith' -v` in the checkout to trace nested and projected relations.
