# Run raw SQL and inspect query plans

Load the newest inspection per trail with a window function and keep the results inside the same typed application service.

## Know which boundary to use

A trail report requires one inspection per trail, chosen by timestamp and then by ID. Grouping by trail and selecting the maximum timestamp loses the matching inspector's name and notes. A window function lets the database rank complete rows. Use a fixed statement when the SQL expresses the operation more clearly than a chain of builder calls.

| Requirement | Forest API | Parameter form |
| --- | --- | --- |
| Add one condition to a builder | `Where` or `RawExpr` | `?`, rebound by the dialect |
| Scan an entire read statement into a slice | [Repository.Raw](/reference/orm#Repository.Raw) | `?`, rebound by the dialect |
| Execute a write and check the affected count | [Engine.Exec](/reference/orm#Engine.Exec) | Native placeholders for the configured executor |
| Inspect the SQL and arguments of a builder | [ToSQL](/reference/orm#QueryBuilder.ToSQL) | Returns the compiled SQL and its arguments |

## Query the latest inspection per trail

Assume an `inspections` table containing `id`, `park_id`, `trail_id`, `inspected_at`, `note` and a nullable `deleted_at`. The report requires only the trail ID, timestamp and optional note. Map those columns to a dedicated read type.

```go
package example

import (
	"context"
	"time"

	"github.com/nuulabhq/goforest/orm"
)

type InspectionSummary struct {
	TrailID     int64
	InspectedAt time.Time
	Note        *string
}

func (InspectionSummary) TableName() string { return "inspections" }

func LatestInspections(ctx context.Context, engine *orm.Engine, parkID int64) ([]InspectionSummary, error) {
	const statement = `
        WITH ranked AS (
            SELECT trail_id, inspected_at, note,
                   ROW_NUMBER() OVER (
                       PARTITION BY trail_id
                       ORDER BY inspected_at DESC, id DESC
                   ) AS position
            FROM inspections
            WHERE park_id = ? AND deleted_at IS NULL
        )
        SELECT trail_id, inspected_at, note
        FROM ranked
        WHERE position = 1
        ORDER BY trail_id
        LIMIT ?`
	return orm.NewRepository[InspectionSummary](engine).Raw(ctx, statement, parkID, 100)
}

func ArchiveInspection(ctx context.Context, engine *orm.Engine, parkID, id int64) error {
	result, err := engine.Exec(ctx,
		"UPDATE inspections SET deleted_at = NOW() WHERE park_id = $1 AND id = $2 AND deleted_at IS NULL",
		parkID, id)
	if err != nil {
		return err
	}
	if result.RowsAffected == 0 {
		return orm.ErrNotFound
	}
	return nil
}
```

For two inspections at the same time, the larger ID wins. Archive that inspection and run the report again on the primary. The previous inspection now wins. Putting `deleted_at IS NULL` inside the ranking query is essential. Filtering only the final row would hide the archived winner and omit the older active record.

The archive statement uses PostgreSQL placeholders. To make this single-column write portable, use `QueryBuilder.Update` on the actual inspection model with explicit filters and a Go timestamp. A custom statement gives the application responsibility for timestamps, version checks and all visibility rules.

## Keep raw reads predictable

`Repository.Raw` maps output column names to model metadata, runs `AfterFind` on scanned rows and closes the result. It does not add the model's default scopes, an automatic soft-delete filter or a preload. A query using the wrong alias can leave a field at zero. Include a fixture where every selected value is nonzero and a second where the note is null.

Raw reads use the read executor. Use a [transaction context](/docs/orm-data/transactions) for related reads that must reach the primary. Avoid treating `Raw` as a way to execute writes on a replica-enabled service. The placeholder rewriter recognizes single-quoted text and treats unquoted `?` characters as parameters. For dialect-specific operators containing question marks, check the generated statement or use the driver's native query interface.

## Explain a related query

Before adding an index, inspect an ordinary query for the same park. This builder represents a flat chronological feed. It has a different plan from the window query above.

```go
feed := orm.Query[InspectionSummary](engine).
    WhereEq("park_id",parkID).WhereNull("deleted_at").
    OrderBy("inspected_at",orm.Desc).Limit(100)
plan, err := feed.Explain(ctx)
if err != nil { return err }
for _, line := range plan { fmt.Println(line) }
```

[Explain](/reference/orm#QueryBuilder.Explain) runs the database's plan command and returns text lines. Passing `true` requests `EXPLAIN ANALYZE` on most dialects and can execute the query. The SQLite path uses `EXPLAIN QUERY PLAN` in both modes. Inspect the exact window statement separately with your database tools. Compare representative data volumes and park sizes before choosing index columns.

```bash
go test ./orm -run TestPreloadWithScopedColumnsFilterAndExplain -v
```
