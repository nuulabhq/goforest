# Archive and restore records

Give rangers an undo window, list archived records separately and permanently remove only records past the retention threshold.

## Pick a retention model

A trail can close temporarily while staff repair a bridge. The public directory should hide it. Staff still need its ID and inspection history, and reopening it should preserve both. A nullable deletion timestamp gives these operations a simple representation.

[SoftDeleteModel](/reference/orm#SoftDeleteModel) embeds the usual ID and creation and update timestamps, then adds an indexed `DeletedAt *time.Time` field. For an existing schema, tag the equivalent field with `orm:"deletedAt"`. Deploy the nullable column before the first application version that queries it. Existing rows with null timestamps remain visible.

## Archive, inspect and restore a trail

Scope each operation to the authorized park. The repository below uses a numeric park identifier and a trail ID. A service can derive it from the park access decision once per request.

```go
package example

import (
	"context"
	"errors"
	"time"

	"github.com/nuulabhq/goforest/orm"
)

type Trail struct {
	orm.SoftDeleteModel
	ParkID int64 `orm:"notNull,index"`
	Name   string
}

func ParkTrails(engine *orm.Engine, parkID int64) *orm.Repository[Trail] {
	return orm.NewRepository[Trail](engine).WithScopes(
		func(q *orm.QueryBuilder[Trail]) *orm.QueryBuilder[Trail] {
			return q.WhereEq("park_id", parkID)
		},
	)
}

func Archived(ctx context.Context, repo *orm.Repository[Trail]) ([]Trail, error) {
	return repo.Query().OnlyTrashed().
		OrderBy("deleted_at", orm.Desc).OrderBy("id", orm.Desc).Limit(50).All(ctx)
}

func PurgeOne(ctx context.Context, repo *orm.Repository[Trail], id int64, before time.Time) error {
	if id <= 0 || before.IsZero() {
		return errors.New("trail and retention cutoff are required")
	}
	n, err := repo.Query().OnlyTrashed().WhereEq("id", id).
		Where("deleted_at < ?", before.UTC()).ForceDelete(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return orm.ErrNotFound
	}
	return nil
}
```

[DeleteByID](/reference/orm#Repository.DeleteByID) calls the repository's builder. For this type it updates `deleted_at` and `updated_at`, matching active rows in the selected park. In a service method returning `error`, archive and inspect the result as follows.

```go
repo := ParkTrails(engine, parkID)
if err := repo.DeleteByID(ctx, trailID); err != nil { return err }
archived, err := repo.Query().OnlyTrashed().WhereEq("id", trailID).First(ctx)
if err != nil { return err }
fmt.Println(archived.Name, archived.DeletedAt)
return nil
```

Run the inspection against the primary if you need immediate confirmation. During a later undo request, reconstruct the scoped repository and call `repo.Restore(ctx, trailID)`. The restore changes only archived rows. Repeating it returns `orm.ErrNotFound`. Decide whether your endpoint should treat that second request as an idempotent success.

## Understand which rows are visible

| Builder | Automatic condition | Example use |
| --- | --- | --- |
| `repo.Query()` | `deleted_at IS NULL` | Public directory |
| `repo.Query().OnlyTrashed()` | `deleted_at IS NOT NULL` | Recovery screen |
| `repo.Query().WithTrashed()` | No deletion predicate | Administrative lookup across both states |

These switches replace each other. The last switch wins. Combine alternative filters inside `orm.Or` and pass the group to `Filter` so that the deletion and park predicates apply to both alternatives. A top-level `OrWhere` adds a separate SQL branch, which can change the meaning of those earlier conditions.

## Keep permanent deletion narrow

[ForceDelete](/reference/orm#QueryBuilder.ForceDelete) issues a physical delete. An ordinary builder's implicit active-only condition is removed. The explicit `OnlyTrashed` state remains effective. The example additionally checks the record ID and retention cutoff in the same statement. If another request already restored the trail, it no longer matches.

Review foreign keys before enabling a purge. A soft delete updates the parent, so an `ON DELETE CASCADE` constraint does not run at archive time. A later physical deletion can trigger that cascade. A unique constraint also continues to include archived rows. Decide whether to restore an existing name, reserve it permanently or introduce a database-specific active-row uniqueness policy through a reviewed [migration](/docs/orm-data/migrations).

## Check side effects and visibility

A repository scope affects operations that call `Query()`. Direct entity updates, raw reads and numeric increments have different paths. Load the current row and check authorization separately for those operations. A stale whole-row update can even write an old nil deletion timestamp back into a row.

Use `repo.Delete(ctx, &trail)` for [delete hooks](/docs/orm-data/lifecycle-hooks). `DeleteByID`, bulk builder mutations and restore skip those entity callbacks. Invalidate any [cached lists](/docs/orm-data/query-caching) after commit and test both the directory and the recovery screen.
