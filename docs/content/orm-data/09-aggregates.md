# Group rows and calculate totals

Turn visitor readings into a ranked report with a time window, per-park totals and a minimum number of samples.

## Filter records and then filter groups

A traffic report should include the busiest parks during a reporting period. Ignore parks with fewer than three readings. The time range belongs in `WHERE` because it chooses individual readings. The sample threshold belongs in `HAVING` because it depends on the group's count.

Assume a `readings` table with `park_id`, `observed_at` and an integer `visitors` column. The output is a different shape from the stored row. Map it to a read-only Go type and select every aggregate with a stable alias. The table name tells Forest where to start the query.

## Build a reusable reporting query

```go
package example

import (
	"context"
	"errors"
	"time"

	"github.com/nuulabhq/goforest/orm"
)

type ParkTraffic struct {
	ParkID  int64
	Samples int64
	Visits  int64
}

func (ParkTraffic) TableName() string { return "readings" }

func TrafficQuery(engine *orm.Engine, start, end time.Time, minSamples int64) *orm.QueryBuilder[ParkTraffic] {
	recorded := orm.Column[time.Time]("observed_at")
	return orm.Query[ParkTraffic](engine).
		Select("park_id", "COUNT(*) AS samples", "COALESCE(SUM(visitors), 0) AS visits").
		Filter(recorded.Gte(start.UTC()), recorded.Lt(end.UTC())).
		GroupBy("park_id").
		Having("COUNT(*) >= ?", minSamples).
		OrderBy("visits", orm.Desc).
		OrderBy("park_id", orm.Asc)
}

func BusiestParks(ctx context.Context, engine *orm.Engine, start, end time.Time) ([]ParkTraffic, error) {
	if !start.Before(end) {
		return nil, errors.New("reporting window is empty")
	}
	return TrafficQuery(engine, start, end, 3).Limit(10).All(ctx)
}
```

Use a half-open interval. A reading taken exactly at the end belongs to the next window. For reports grouped by a park's local calendar, calculate both local boundaries in its location before handing them to this function. Converting each endpoint to UTC preserves the interval across clock changes.

## Predict the output

Suppose park 7 records 14, 12 and 15 visitors. Park 8 records 49 once. Park 9 records 20, 10 and 11. All seven records fit inside the time range.

| Park | Samples | Sum | Report outcome |
| --- | --- | --- | --- |
| 7 | 3 | 41 | First because its park ID is lower |
| 8 | 1 | 49 | Excluded by the sample threshold |
| 9 | 3 | 41 | Second |

The secondary order makes tied results predictable. `COUNT(*)` counts every selected record, including a row whose visitor value is null. Use `COUNT(visitors)` for a threshold on non-null observations. `COALESCE` substitutes zero when all values in a group are null. A park with no readings has no group to coalesce. Start at `parks` and [left join](/docs/orm-data/joins) readings to include those parks, then count the non-null child ID.

## Inspect parameter order

```go
sqlText, args := TrafficQuery(engine, start, end, 3).Limit(10).ToSQL()
fmt.Println(sqlText, args)
```

PostgreSQL receives two bound timestamps, the minimum count and the limit, in that order. [Having](/reference/orm#QueryBuilder.Having) rebinds `?` after the `WHERE` parameters. A second `Having` call replaces the first. Combine related tests in one expression, such as `Having("COUNT(*) >= ? AND SUM(visitors) >= ?", 3, minimum)`.

[GroupBy](/reference/orm#QueryBuilder.GroupBy) quotes each argument as an identifier. For computed groups such as calendar buckets, write the expression in a fixed [Raw](/reference/orm#Repository.Raw) query or expose a view with a named bucket column. Keep raw expressions independent of request text.

## Count the right thing

The report contains **two qualifying parks** from seven readings. In v0.6.0, `Count` wraps grouped queries in a subquery, retaining the projection, joins, row predicates, grouping and `HAVING`. It drops ordering, limits, offsets and row locks. `Paginate` uses this count.

```go
page, err := TrafficQuery(engine, start, end, 3).Paginate(ctx, 2, 1)
if err != nil {
    return err
}
fmt.Println(page.Total, page.TotalPages) // 2 2
for _, park := range page.Items {
    fmt.Println(park.ParkID, park.Visits) // 9 41
}
```

To count readings instead, start a separate ungrouped query with just the time filter. To display only **Next** and **Previous**, [SimplePaginate](/reference/orm#QueryBuilder.SimplePaginate) can skip the count entirely.

**Forest v0.5.0** counts source rows, so the same call reports seven. On that release, count qualifying groups explicitly. The following PostgreSQL form can be scanned into a struct with a `Total int64` field using `Repository.Raw`, which rebinds the placeholders.

```sql
SELECT COUNT(*) AS total
FROM (
    SELECT park_id
    FROM readings
    WHERE observed_at >= ? AND observed_at < ?
    GROUP BY park_id
    HAVING COUNT(*) >= ?
) AS qualified
```

If the list and count must describe one snapshot, check the database isolation level used for those reads. The query builder itself provides no snapshot across statements.
