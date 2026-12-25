# Validate writes and run model hooks

Normalize input before validation, derive a display field after reading, and identify the write paths that skip entity callbacks.

## Keep a row valid across entry points

A ranger can register a station through an HTTP form or a CSV import. Both must normalize its code, reject a blank label and display a human-readable summary. Put normalization on the model when every entity write should share it. Keep permissions and operations involving several records in a service where the caller and transaction are explicit.

Forest recognizes methods through small Go interfaces. Implement them on the model pointer so changes affect the value being persisted. The engine enables validation on entity writes by default.

## Implement the callbacks

```go
package example

import (
	"context"
	"errors"
	"strings"

	"github.com/nuulabhq/goforest/orm"
)

type Station struct {
	orm.Model
	Code      string `orm:"unique,notNull" validate:"required"`
	Label     string `orm:"notNull" validate:"required,min=2"`
	Operating bool
	Display   string `orm:"-"`
}

func (s *Station) normalize() {
	s.Code = strings.ToUpper(strings.TrimSpace(s.Code))
	s.Label = strings.TrimSpace(s.Label)
}

func (s *Station) BeforeCreate(context.Context) error { s.normalize(); return nil }
func (s *Station) BeforeUpdate(context.Context) error { s.normalize(); return nil }
func (s *Station) BeforeDelete(context.Context) error {
	if s.Operating {
		return errors.New("close the station before removal")
	}
	return nil
}
func (s *Station) AfterFind(context.Context) error {
	s.Display = s.Code + " / " + s.Label
	return nil
}

func RegisterStation(ctx context.Context, repo *orm.Repository[Station], code, label string) (*Station, error) {
	row := Station{Code: code, Label: label, Operating: true}
	if err := repo.Create(ctx, &row); err != nil {
		return nil, err
	}
	return repo.FindByID(ctx, row.ID)
}
```

On a primary-only connection, `RegisterStation(ctx, stations, "  n7 ", " East Gate ")` returns a row with `Display` equal to `N7 / East Gate`. The reload matters. `Display` is skipped by the ORM and `AfterFind` populates it only when a row is read. A label containing spaces alone is trimmed to an empty string before validation, so the insert fails.

## Follow the order of a write

1. `Create` fills zero creation and update timestamps and initializes a signed zero version to one when present.
2. [BeforeCreate](/reference/orm#BeforeCreater) runs and can change values or return an error. Forest validates the resulting entity unless `WithValidateOnWrite(false)` was configured.
3. The repository constructs and executes the insert. On a generated-key path, it assigns the returned primary key.
4. [AfterCreate](/reference/orm#AfterCreater) runs. At this point SQL has already executed. The callback receives the operation context, including a transaction if the caller started one.

`Update` requires a nonzero primary key. It stamps the update time before invoking `BeforeUpdate`. The successful statement advances a configured version before `AfterUpdate` runs. A rejected update can still leave changed timestamps or normalized fields in the in-memory object. Reload before returning persisted state to a client.

## Choose operations that honor your rule

| Operation | Callback behavior |
| --- | --- |
| `CreateMany` | Runs the create path for each entity in one transaction. |
| `CreateBatch` | Prepares every input, sends one statement, then runs after-create hooks. |
| `Upsert` | Runs the create callbacks, including on conflict. |
| `Delete` or entity `ForceDelete` | Runs before-delete and after-delete around the removal. |
| `DeleteByID`, `Restore`, builder updates and counter increments | No per-entity callbacks. |
| `All`, `First`, `Raw` and `Stream` | Run after-find on freshly scanned root rows. |

For example, `stations.Delete(ctx, row)` checks the operating state on the supplied object. `stations.DeleteByID(ctx, row.ID)` never loads that object. A stale copy can also contain an outdated operating state. If deletion must depend on the current database value, use an atomic predicate such as `WhereEq("operating", false)` or a [locked read](/docs/orm-data/row-locking) in the same transaction.

## Keep callbacks reliable

An error returned by an after-write hook is still an error to the caller. Outside a transaction the change may already be committed. If a second database action must succeed together with the first, return both errors through a [transaction callback](/docs/orm-data/transactions). Queue external delivery only after commit or store pending work in the same transaction.

[AfterFind](/reference/orm#AfterFinder) runs before the root result receives its preloaded relations. It can see zero values from projections. A query cache hit returns a JSON-decoded result directly. Derive only cheap fields from the known projection here and avoid a repository lookup inside every callback.

```bash
go test ./orm -run 'TestRepositoryCRUDHooksBatchUpsertAndAtomicIncrement|TestORMStreamIteratorsAndReusableScopes' -v
```
