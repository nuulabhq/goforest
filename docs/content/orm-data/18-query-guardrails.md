# Set query budgets and inspect SQL

Measure a request's database work, flag expensive query patterns and distinguish SQL execution time from row scanning.

## Start with a measurable request

A directory page should execute one parent query and one batched child query. A change to the renderer accidentally starts querying each park in a loop. Both implementations produce the same JSON. A query budget catches the extra database calls when a response assertion alone would pass.

Engine middleware applies to calls made through that engine. Install it once during setup. The counter is separate and belongs to a request. Start a new one for each operation you want to measure, then pass the returned context to all participating repositories.

## Instrument a bounded read

```go
package example

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"github.com/nuulabhq/goforest/orm"
)

type Trail struct {
	orm.Model
	ParkID int64
	Name   string
}

func DirectoryEngine(pool *sql.DB, log *slog.Logger, strict bool) *orm.Engine {
	report := func(v orm.GuardrailError) {
		log.Warn("directory query policy", "code", v.Code, "table", v.Table)
	}
	return orm.NewSQL(pool, orm.PostgresDialect{}, orm.WithLogger(log)).
		Use(orm.BudgetMiddleware(orm.BudgetConfig{
			MaxQueriesPerContext: 2, MaxDuration: 200 * time.Millisecond,
			Strict: strict, OnViolation: report,
		}), orm.LintMiddleware(orm.LintConfig{
			DisallowUnboundedSelect: true, DisallowUnscopedWrite: true,
			DisallowSelectStar: true, Strict: strict, OnViolation: report,
		}))
}

func ListTrails(ctx context.Context, engine *orm.Engine, parkID int64) ([]Trail, int64, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	tracked, counter := orm.WithQueryBudget(ctx)
	rows, err := orm.Query[Trail](engine).WhereEq("park_id", parkID).
		OrderBy("id", orm.Asc).Limit(25).All(tracked)
	return rows, counter.Count(), err
}
```

Pass a configured PostgreSQL pool and `slog.Default()`. A successful call returns one counted statement. The one-second context covers fetching and scanning. The 200 ms budget measures the middleware call. Returning the counter lets a test assert the cost alongside the result.

`Strict: false` calls the violation callback and logs warnings. Use one logging path if you want one entry per violation. Start with observed data, choose separate limits for reporting jobs and interactive endpoints, then enable strict rejection for reviewed paths.

## Verify enforcement

With `strict` enabled, run a small experiment using a fresh tracker. In a function returning `error`, issue three bounded requests in the same context.

```go
tracked, counter := orm.WithQueryBudget(ctx)
for range 3 {
    _, err := orm.Query[Trail](engine).Limit(1).All(tracked)
    if err != nil {
        fmt.Println(counter.Count(), errors.Is(err, orm.ErrBudgetExceeded))
        return err
    }
}
return nil
```

The third attempt reports `3 true`. The tracker increments before the middleware rejects the operation. The counter therefore describes attempted calls through this middleware. It is not a database-side execution count.

## Know the coverage boundary

- [BudgetMiddleware](/reference/orm#BudgetMiddleware) counts only when `MaxQueriesPerContext` is positive and [WithQueryBudget](/reference/orm#WithQueryBudget) has attached a tracker.
- Multi-row queries and ordinary executions pass through the middleware. The engine's direct single-row path, used for `Count`, `Ping` and some `RETURNING` statements, calls the executor directly. Cache hits skip the executor too.
- [LintMiddleware](/reference/orm#LintMiddleware) checks SQL text. A soft-delete condition can satisfy the presence of `WHERE` while still allowing changes to every active row. A `LIMIT` check also cannot estimate the cost of a large sort. Check the affected count on writes and inspect plans for expensive reads.
- The duration check runs after the inner operation returns. A strict time violation can surface after a write has executed. Avoid automatically replaying a write on this error.
- `CancelOnTimeout` wraps the inner call in a child context and cancels it on return. A streaming driver can still need its context while rows are being consumed. For these reads, put the deadline around the complete operation as shown above.

## Investigate a slow response

Start with `ToSQL()` to inspect placeholders and projection size. Use [Explain](/reference/orm#QueryBuilder.Explain) on a representative query with an appropriate database account. Enabling analysis can execute the query. Check whether the time is spent waiting for a [pool connection](/docs/databases-datalakes-nosql/postgres-pools), executing the statement, scanning rows or serializing the response. Avoid `Debug()` with private input because it logs arguments.

```bash
go test ./orm -run 'TestORMQueryBudgetsAndLintMiddleware|TestPreloadWithScopedColumnsFilterAndExplain' -v
```
