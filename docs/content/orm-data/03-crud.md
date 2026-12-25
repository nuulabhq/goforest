# Create, read, update and delete rows

Build a trail catalog service that issues identifiers, lists visible records and changes only the fields an editor can control.

## Choose a write method by its intent

A ranger registers a trail and later corrects its name. The registration form supplies a park and name. The edit form accepts just the new name. Keep both operations separate from the database row type. A caller should never have to submit the creation timestamp, the row ID or an internal inspection note to correct a spelling mistake.

Start with a migrated `trails` table. The following service receives a [Repository](/reference/orm#Repository) through its constructor. In a Forest module, add `orm.ForFeature[Trail]()` and `forest.Provider(NewCatalog)` to `Providers`. In a worker, call `NewCatalog(orm.NewRepository[Trail](engine))` directly. Both paths use the same service.

## Write a catalog service

```go
package example

import (
	"context"
	"errors"
	"strings"

	"github.com/nuulabhq/goforest/orm"
)

type Trail struct {
	orm.Model
	Park           string `orm:"notNull,index" validate:"required"`
	Name           string `orm:"notNull" validate:"required"`
	InspectionNote string `json:"-"`
}

type Catalog struct{ trails *orm.Repository[Trail] }

func NewCatalog(trails *orm.Repository[Trail]) *Catalog {
	return &Catalog{trails: trails}
}

func (s *Catalog) Register(ctx context.Context, park, name string) (*Trail, error) {
	row := Trail{Park: strings.TrimSpace(park), Name: strings.TrimSpace(name)}
	if err := s.trails.Create(ctx, &row); err != nil {
		return nil, err
	}
	return &row, nil
}

func (s *Catalog) Get(ctx context.Context, park string, id int64) (*Trail, error) {
	return s.trails.Query().WhereEq("park", park).WhereEq("id", id).First(ctx)
}

func (s *Catalog) Rename(ctx context.Context, park string, id int64, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("trail name is required")
	}
	n, err := s.trails.Query().WhereEq("park", park).WhereEq("id", id).
		Update(ctx, map[string]any{"name": name})
	if err != nil {
		return err
	}
	if n == 0 {
		return orm.ErrNotFound
	}
	return nil
}

func (s *Catalog) Remove(ctx context.Context, park string, id int64) error {
	n, err := s.trails.Query().WhereEq("park", park).WhereEq("id", id).Delete(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return orm.ErrNotFound
	}
	return nil
}
```

Resolve the park from the caller's authorized memberships. The update and removal include that park in the SQL predicate. The database checks it at the same time it applies the change. This model uses `orm.Model`, so removal is permanent. For an undo window, switch to [soft deletes](/docs/orm-data/soft-deletes) before creating the table.

## Follow a record through the service

With the service available as `catalog`, create the row, keep its generated ID and fetch the updated state. The following caller returns `(*Trail, error)`.

```go
trail, err := catalog.Register(ctx, "cedar", "West Fork")
if err != nil { return nil, err }
if err := catalog.Rename(ctx, "cedar", trail.ID, "West Fork Loop"); err != nil {
    return nil, err
}
return catalog.Get(ctx, "cedar", trail.ID)
```

On a primary connection the final read returns `West Fork Loop`. The original variable still says `West Fork`. A builder update sends SQL directly and cannot mutate a previously loaded object. With [read replicas](/docs/orm-data/transactions), plan for delay before the new value is visible.

## Pick the right read and update behavior

| Method | Use it when | Important behavior |
| --- | --- | --- |
| `FindByID` or `First` | An absent row is exceptional | Match `orm.ErrNotFound` with `errors.Is`. |
| `FirstOrNil` | Absence is an ordinary outcome | Check the error before testing the pointer. |
| `All` | You need a collection | Specify an order and a sensible limit or [paginate](/docs/orm-data/pagination). |
| `Repository.Update` | You loaded the full row and need hooks or a version check | Writes every writable non-key field except creation time, including zero values. |
| `QueryBuilder.Update` | A patch affects named columns | Returns the affected count and stamps the update time. Validate patch fields yourself. |
| `Save` | The primary key distinguishes new from existing | A nonzero key chooses update. A missing row will not become an insert. |

`Create` stamps missing timestamps and populates an auto-generated key when supported by the executor. Ordinary zero values are included in the insert, even if the DDL has a default. Initialize application defaults explicitly. Use [upsert](/docs/orm-data/batch-upsert) when a unique external identifier determines whether the record exists.

## Diagnose destructive or missing changes

A projection such as `Select("id", "name")` leaves unselected Go fields at zero. Passing that result to `Repository.Update` can erase an inspection note. Use a patch or load the whole entity. Never pass an arbitrary client map to the update builder. Construct a map of allowed column names.

Builder writes use the filter clauses. Calling `Limit(1)` on a builder cannot restrict an update or delete to one row. Use a key predicate and verify the count. A driver reporting only changed rows can return zero for an unchanged value. Check that convention before mapping zero to a missing record on another database.

```bash
go test ./orm -run 'TestRepositoryCRUDHooksBatchUpsertAndAtomicIncrement|TestForestDIForFeatureAndTracingIntegration' -v
```
