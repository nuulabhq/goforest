# Check a driver and its SQL dialect

Build a small compatibility test for the exact query your application runs and learn which checks still require a live database.

## Start with an operation

“Does Forest support this database?” becomes easier to answer when you specify what the application does. An audit page might need an ordered read with a filter, an offset and a limit. An invoice endpoint may also require a transaction, a generated ID and a unique constraint. The two paths can have very different support levels on the same backend.

Start with a small fixture for the audit page. Record the selected dialect, expected arguments in order, driver version and database version. A pass on one query gives you a baseline for the next change.

## Use one query for preview and deployment

An internal audit page needs rows 21 through 30 for one park. Expose a builder that takes a real engine when executing and a dialect-only engine when previewing. Keeping the projection, order and paging in one function makes it harder for the CI fixture to drift away from the actual report.

```go
package example

import (
	"context"
	"fmt"

	"github.com/nuulabhq/goforest/orm"
)

type Audit struct {
	ID   int64
	Park string
}

func AuditPage(engine *orm.Engine, park string) *orm.QueryBuilder[Audit] {
	return orm.Query[Audit](engine).Select("id", "park").
		WhereEq("park", park).OrderBy("id", orm.Asc).Limit(10).Offset(20)
}

func Preview(driver string) (string, []any, error) {
	dialect, err := orm.DialectFor(driver)
	if err != nil {
		return "", nil, err
	}
	text, args := AuditPage(orm.New(nil, dialect), "north").ToSQL()
	return text, args, nil
}

func CheckFixture(ctx context.Context, engine *orm.Engine) error {
	rows, err := AuditPage(engine, "north").All(ctx)
	if err != nil {
		return err
	}
	if len(rows) != 10 {
		return fmt.Errorf("audit fixture returned %d rows", len(rows))
	}
	for i, row := range rows {
		if row.ID != int64(i+21) || row.Park != "north" {
			return fmt.Errorf("unexpected audit row at offset %d: %+v", i+20, row)
		}
	}
	return nil
}
```

Use `Preview("postgres")`, `Preview("sqlserver")` and `Preview("oracle")` to check statement shape and parameter order. The argument to `Preview` is a Forest dialect name or alias. A nil executor is suitable for generating SQL only. `CheckFixture` requires a working connection to a database containing a known `audits` table.

## Prepare a repeatable dataset

For this fixture, create an isolated table with a numeric `id` primary key and a text `park` column. Supply explicit positive IDs from 1 through 32. The following fragment assumes a migrated test table that permits explicit IDs.

```go
rows := make([]Audit, 0, 33)
for i := int64(1); i <= 32; i++ {
    rows = append(rows, Audit{ID:i, Park:"north"})
}
rows = append(rows, Audit{ID:0, Park:"south"})
_, err := orm.NewRepository[Audit](engine).CreateBatch(ctx, rows)
if err != nil { return err }
return CheckFixture(ctx,engine)
```

The extra row sorts before all the North rows. If a caller accidentally removes the park condition, the page contents shift and the check fails. Use the target's own fixture loader for a backend without multi-row insert support. Keep seed failures separate from read failures. The matrix below the overview records which operations were checked by the framework itself.

## Test the difference between syntax and registration

Save `portability_test.go` and run `go test -v portability_test.go` from a module that includes Forest. This test intentionally avoids opening connections.

```go
package example_test

import (
    "database/sql"
    "reflect"
    "strings"
    "testing"

    "github.com/nuulabhq/goforest/orm"
)

type Audit struct { ID int64; Park string }

func TestAuditPage(t *testing.T) {
    t.Log("registered drivers", sql.Drivers())
    for _, tc := range []struct {
        name string
        clause string
        args []any
    }{
        {"postgres", "LIMIT $2 OFFSET $3", []any{"north", 10, 20}},
        {"sqlserver", "OFFSET @p2 ROWS FETCH NEXT @p3 ROWS ONLY", []any{"north", 20, 10}},
        {"oracle", "OFFSET :2 ROWS FETCH NEXT :3 ROWS ONLY", []any{"north", 20, 10}},
    } {
        t.Run(tc.name, func(t *testing.T) {
            dialect, err := orm.DialectFor(tc.name)
            if err != nil { t.Fatal(err) }
            db := orm.New(nil, dialect)
            query, args := orm.Query[Audit](db).WhereEq("park", "north").
                OrderBy("id", orm.Asc).Limit(10).Offset(20).ToSQL()
            t.Log(dialect.Name(), query, args)
            if !strings.Contains(query, tc.clause) || !reflect.DeepEqual(args, tc.args) {
                t.Fatal("unexpected pagination or parameter order")
            }
        })
    }
}
```

The park value stays first. PostgreSQL binds the limit before the offset. SQL Server and Oracle bind the offset before the fetch count. Reusing the same argument slice with a newly formatted query could return the wrong page even when both databases accept the statement.

## Run a target-specific acceptance check

Configure the real [connection pool](/docs/databases-datalakes-nosql/connections) in a disposable database. Seed 32 rows for North and another row for South. Query the page above. With North IDs 1 through 32, expect IDs 21 through 30 in order. Repeat after inserting a South row before that range to prove filtering happens before pagination.

Extend the fixture according to the operation.

| Requirement | Signal to capture |
| --- | --- |
| Transaction rollback | A second connection cannot find a row after a deliberate rollback. |
| Generated IDs | Two inserts return distinct identifiers and both are readable. |
| Time handling | A known timestamp round trips with the required precision and time zone. |
| Cancellation | A timed-out read releases the connection for a later request. |

## Record limits as part of the result

Keep SQL generation tests in ordinary CI. Run integration tests separately where the real target is available. An unavailable target should appear as skipped or unverified in the report. Record the account permissions and server settings that influenced the outcome. See [the full compatibility matrix](/docs/compatibility) and [schema checks](/docs/compatibility/schema-contracts) for a separate way to catch missing tables and columns.
