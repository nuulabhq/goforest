# Join tables into a read model

Build a public trail directory and an administrative report that also includes parks with no visible trails.

## Decide what one result row represents

A park page needs a park with a nested slice of trails. A flat directory needs one result per trail and the name of its park. A [preload](/docs/orm-data/relations) assembles a nested object. A SQL join gives you a flat row that can contain columns from both tables, with filtering and ordering applied before the database returns results.

Assume `parks(id, name, region)` and `trails(id, park_id, name, deleted_at)`. Both tables have an `id` and a `name`. Create a separate type for this projection. SQL aliases need to match the column names Forest infers from its fields. Do not pass this type to migrations. It describes the report, even though `TableName` points to the real base table.

## List the trails in one region

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest/orm"
)

type DirectoryRow struct {
	ParkID    int64
	ParkName  string
	TrailID   *int64
	TrailName *string
}

func (DirectoryRow) TableName() string { return "parks" }

func Directory(engine *orm.Engine, region string, includeEmpty bool) *orm.QueryBuilder[DirectoryRow] {
	const on = "trails.park_id = parks.id AND trails.deleted_at IS NULL"
	q := orm.Query[DirectoryRow](engine).
		Select("parks.id AS park_id", "parks.name AS park_name",
			"trails.id AS trail_id", "trails.name AS trail_name")
	if includeEmpty {
		q.LeftJoin("trails", on)
	} else {
		q.Join("trails", on)
	}
	return q.Filter(orm.TableColumn[string]("parks", "region").Eq(region)).
		OrderBy("park_id", orm.Asc).OrderBy("trail_id", orm.Asc)
}

func PublicDirectory(ctx context.Context, engine *orm.Engine, region string) ([]DirectoryRow, error) {
	return Directory(engine, region, false).Limit(100).All(ctx)
}
```

[Join](/reference/orm#QueryBuilder.Join) adds an inner join. When a park has no matching trail, the public list has no row for it. [LeftJoin](/reference/orm#QueryBuilder.LeftJoin) retains it. The pointers in the read type represent the nullable values produced by the left join, even when both columns on the underlying trail table are required.

## Keep unmatched parks in an audit

Imagine Cedar has two open trails, Birch has one archived trail, and Elm has no trails at all. A ranger wants all three parks on a review screen. Reuse the builder with `includeEmpty` enabled.

```go
rows, err := Directory(engine, "north", true).Limit(100).All(ctx)
if err != nil { return err }
for _, row := range rows {
    if row.TrailID == nil {
        fmt.Printf("%s needs a trail review\n", row.ParkName)
    }
}
```

The audit contains four rows. Cedar appears twice. Birch and Elm each appear once with nil trail columns. Moving `trails.deleted_at IS NULL` out of the join condition and into `WHERE` changes this result. Birch would first match its archived row, then lose it during filtering. No replacement row appears. Keep the child visibility rule in `ON` if the left-side row must survive.

The query type has no automatic soft-delete metadata. Forest can only infer that rule from the mapped base model. Explicitly describe the visibility of joined tables.

## Inspect the generated statement

```go
sqlText, args := Directory(engine, "north", true).Limit(100).ToSQL()
fmt.Println(sqlText, args)
```

On PostgreSQL expect a `LEFT JOIN "trails" ON ...`, then `"parks"."region" = $1` and `LIMIT $2`. Region and limit are bound values. The join condition and the projection expressions are application-owned SQL. The `on` argument accepts a literal expression and has no accompanying argument list. Bind values in filters and use [TableColumn](/reference/orm#TableColumn) to qualify fields when a name appears on both sides.

## Troubleshoot unexpected results

- **Ambiguous column in the order.** Use the two selected output aliases. In this release, calling `Asc()` on a qualified scalar column can still render `ORDER BY "id"`. Both inputs have that column, so PostgreSQL rejects the sort. Inspect the final SQL for every ordering term.
- **Only one name is populated.** The scanner uses result column names. Give each occurrence its own alias. An unmapped output column can be discarded silently.
- **A park disappears between pages.** A join paginates joined rows. A page of ten rows can belong to one park. For ten parks plus all their trails, paginate the parks first and preload children.
- **A total is too large.** `Count` counts the matching joined rows. Use a dedicated [aggregate query](/docs/orm-data/aggregates) to count parks or calculate trail counts by park.
- **A filtered join is slow.** Inspect the query and its plan with [Explain](/reference/orm#QueryBuilder.Explain). Check the join column and the region predicate against your indexes. A plan using a tiny fixture may look very different from the plan with actual cardinalities.
