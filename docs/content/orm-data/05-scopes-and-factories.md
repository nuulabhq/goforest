# Share query scopes and build fixtures

Reuse trail visibility rules across screens and generate predictable data for a service, a worker and an integration test.

## Turn a repeated condition into a scope

A public directory, a map and a walking guide all show published trails. The directory can also filter by difficulty. Copying the same conditions into every controller makes it easy to forget one when the visibility rules change.

A [Scope](/reference/orm#Scope) receives a query builder and returns the builder to use next. A scope can capture a verified park ID, add conditions and leave ordering or pagination to the consumer. Create a derived repository for the public subset and leave the original repository available to authorized editorial code.

```go
package example

import (
	"context"
	"fmt"

	"github.com/nuulabhq/goforest/orm"
)

type Trail struct {
	orm.SoftDeleteModel
	ParkID     int64 `orm:"index,notNull"`
	Name       string
	Difficulty string
	Published  bool
}

func PublicInPark(parkID int64) orm.Scope[Trail] {
	return func(q *orm.QueryBuilder[Trail]) *orm.QueryBuilder[Trail] {
		return q.WhereEq("park_id", parkID).WhereEq("published", true)
	}
}

func Difficulty(levels ...string) orm.Scope[Trail] {
	return func(q *orm.QueryBuilder[Trail]) *orm.QueryBuilder[Trail] {
		return q.Filter(orm.Column[string]("difficulty").In(levels...))
	}
}

func FamilyWalks(ctx context.Context, repo *orm.Repository[Trail], parkID int64) ([]Trail, error) {
	visible := repo.WithScopes(PublicInPark(parkID))
	return visible.Scoped(Difficulty("easy", "moderate")).OrderBy("id", orm.Asc).Limit(20).All(ctx)
}

func TrailFactory(repo *orm.Repository[Trail], parkID int64) *orm.Factory[Trail] {
	return orm.NewFactory(repo, func(n int) Trail {
		return Trail{ParkID: parkID, Name: fmt.Sprintf("Trail %03d", n), Difficulty: "easy"}
	})
}

func SeedWalks(ctx context.Context, engine *orm.Engine, parkID int64) error {
	return engine.Seed(ctx, orm.SeederFunc{
		Label: "public walks",
		Fn: func(tx context.Context, db *orm.Engine) error {
			f := TrailFactory(orm.NewRepository[Trail](db), parkID)
			live := f.State(func(row *Trail) { row.Published = true })
			if _, err := live.CreateMany(tx, 2); err != nil {
				return err
			}
			_, err := f.Create(tx)
			return err
		},
	})
}
```

Run `SeedWalks(ctx, engine, 7)` once against an empty migrated table. A call to `FamilyWalks` for park 7 should return `Trail 001` and `Trail 002`. An unrestricted read also sees the unpublished `Trail 003`. The derived factory and the original share a sequence counter. The published state is specific to the derived factory.

## Choose how long a scope lasts

- [WithScopes](/reference/orm#Repository.WithScopes) creates a copy of the repository. Every new builder it produces gets those scopes, including `FindByID` and `Count`.
- [Scoped](/reference/orm#Repository.Scoped) adds one-off scopes to a new builder, after the repository defaults.
- `QueryBuilder.Scopes` modifies the current chain in the order given. Put reusable conditions first and endpoint-specific limits last.

An empty `In` list compiles to a false predicate. This is useful when the caller has no permitted categories. If an absent optional filter should mean every category, omit the difficulty scope in that branch. Group alternatives under `orm.Or` so earlier park and publication conditions apply to every alternative.

A scope is a query convention. Direct repository methods such as whole-row `Update` and `Increment` construct their own SQL. Do not rely on a default scope to constrain those statements. See [scoped writes](/docs/orm-data/crud) for an atomic update with an explicit ownership predicate.

## Make test data without writing rows

```go
f := TrailFactory(nil, 7)
sample := f.StateSeq(func(row *Trail, n int) {
    row.Published = n%2 == 0
}).MakeMany(4)
```

`Make` and `MakeMany` permit a nil repository. Each call runs the builder, then registered states, then any call-specific overrides. No database timestamps or generated keys appear. Use this path for response mapping and validation tests.

## Keep seed jobs predictable

[Factory.CreateMany](/reference/orm#Factory.CreateMany) persists one entity at a time. Unlike `Repository.CreateMany`, the factory itself does not open a transaction. The example wraps the work in [Engine.Seed](/reference/orm#Engine.Seed), which runs each supplied seeder in order in one transaction. Return errors from the callback and use its context for all operations.

A seed label identifies failures. It does not record an applied version. Running this fixture twice adds another set of rows. For repeatable reference data use unique stable keys and [upsert](/docs/orm-data/batch-upsert).

```bash
go test ./orm -run 'TestORMModelFactoryMakeStateAndCreateMany|TestORMStreamIteratorsAndReusableScopes' -v
```
