# Batch inserts and upserts

Import trail counters in chunks, decide when to collect generated keys and replay corrections without creating duplicate rows.

## Separate new readings from revised readings

A visitor counter uploads yesterday's hourly totals. Most files contain new rows. A technician sometimes submits corrected totals for hours already imported. Assign each reading a stable external ID, such as `north-gate/2026-05-01T09:00Z`. The same hour must have the same ID in both files. Enforce uniqueness in the database.

Choose a [repository operation](/reference/orm#Repository) by the contract you need to offer the caller.

| Operation | Database work | What the caller receives |
| --- | --- | --- |
| `CreateMany` | One `Create` per row in a transaction | Generated IDs on the input slice when the driver supports them |
| `CreateBatch` | A single multi-row insert | Affected row count, without generated IDs |
| `Upsert` | One dialect-specific insert with conflict handling per call | The submitted entity and a key on a supported `RETURNING` path |
| `FindOrCreate` | Lookup, then a separate insert on a miss | A row and a boolean indicating creation |

## Import a new file in one transaction

Use `CreateBatch` when the source contains only fresh readings and the caller needs a count. Chunking controls the number of bound parameters per statement. Each writable field adds a parameter for each row. The example size of 200 is a starting point for this model. Adjust it for the configured driver, statement size and observed latency.

```go
package example

import (
	"context"
	"slices"

	"github.com/nuulabhq/goforest/orm"
)

type Reading struct {
	orm.Model
	SourceKey string `orm:"unique,notNull" validate:"required"`
	Visitors  int64  `orm:"notNull" validate:"gte=0"`
}

func ImportFile(ctx context.Context, engine *orm.Engine, input []Reading) (int64, error) {
	if len(input) == 0 {
		return 0, nil
	}
	repo := orm.NewRepository[Reading](engine)
	var total int64
	err := engine.Transaction(ctx, func(tx context.Context) error {
		for chunk := range slices.Chunk(input, 200) {
			n, err := repo.CreateBatch(tx, chunk)
			if err != nil {
				return err
			}
			total += n
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return total, nil
}

func CorrectReading(ctx context.Context, engine *orm.Engine, key string, total int64) error {
	row := Reading{SourceKey: key, Visitors: total}
	return orm.NewRepository[Reading](engine).Upsert(ctx, &row, "source_key")
}
```

For 450 rows this produces three inserts inside a transaction. A duplicate in the last chunk fails the import and the callback requests rollback. The function returns zero with the error, so the caller cannot accidentally display a count of committed rows gathered before failure. If the final commit itself fails, reconcile the source IDs before restarting.

## Apply a correction

Call the following from a worker with a configured PostgreSQL engine. The unique constraint on `source_key` must already exist in the migrated schema.

```go
key := "north-gate/2026-05-01T09:00Z"
if err := CorrectReading(ctx, engine, key, 28); err != nil { return err }
return CorrectReading(ctx, engine, key, 31)
```

If the key was absent, the first call creates the row. The second replaces the count with 31. [Upsert](/reference/orm#Repository.Upsert) excludes the conflict columns, primary key and creation timestamp from its update list. It includes other writable values, even their zero values. Adding a new field to the model changes what a correction can overwrite. Keep unrelated manual annotations in another table or provide a narrower write type mapped to the same table.

For a count that should increase by a delta, use `repo.Increment(ctx, id, "visitors", 3)`. That generates one arithmetic update by primary key. Replaying it adds another three. Use absolute readings for retryable imports and reserve increments for commands whose execution you can account for.

## Recognize failure modes

- **A batch receives zero IDs.** The multi-row path never scans returned keys. Use `CreateMany` when a second table immediately needs the new IDs. After rollback discard IDs already written into Go values.
- **Unexpected primary-key conflict.** Forest omits an auto-increment key from a batch only when every row has a zero key. Split imported explicit keys from newly generated keys.
- **The wrong hook ran.** Batch insertion runs create preparation per row and after-create callbacks after the whole statement. Upsert uses create hooks even on conflict. Neither path performs [optimistic update checks](/docs/orm-data/optimistic-locking).
- **Two workers raced.** `FindOrCreate` issues an initial read and can lose a race before its insert. Use a unique database constraint and define a conflict policy.
- **A warehouse rejects the statement.** Inspect the dialect's upsert clause. Some dialects lack a native clause in Forest. Validate the operation against your target before using it for corrections.

```bash
go test ./orm -run TestRepositoryCRUDHooksBatchUpsertAndAtomicIncrement -v
```
