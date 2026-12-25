# Detect missing tables and columns

Generate a contract from your models and make startup fail predictably if the deployed schema lacks a required field.

## Know which check you are running

A [migration checksum](/docs/orm-data/migrations) identifies a change to previously recorded SQL. A [data contract](/reference/orm#DataContract) describes the structure expected by the current application. The database can have an intact migrations table and still be missing a column, for example after connecting to the wrong schema.

A contract stores more detail than the current live verifier checks. The verifier compares table and column names case-insensitively. It allows extra columns. It does not compare types, defaults, indexes, foreign keys or policy behavior. Keep separate checks for those requirements.

## Generate and check an artifact

The build environment has access to the application's models. The deployment environment has access to the target database. Separate the two phases so the deployment checks the approved artifact. Regenerating a document from a different revision during deployment can hide a mismatch between the artifact and the binary.

```go
package example

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/nuulabhq/goforest/orm"
)

type Trail struct {
	ID   int64  `orm:"primaryKey"`
	Name string `orm:"notNull"`
}

func ExportTrailContract(path string) error {
	compiler := orm.New(nil, orm.PostgresDialect{})
	_, err := compiler.ExportContractJSON(path, Trail{})
	return err
}

func CheckTrailContract(ctx context.Context, engine *orm.Engine, path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read schema contract: %w", err)
	}
	expected, err := orm.ParseContractJSON(raw)
	if err != nil {
		return fmt.Errorf("parse schema contract: %w", err)
	}
	if expected.Dialect != engine.Dialect().Name() {
		return fmt.Errorf("contract for %s, engine for %s", expected.Dialect, engine.Dialect().Name())
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	report, err := engine.VerifyContract(ctx, expected)
	if err != nil {
		return fmt.Errorf("inspect database: %w", err)
	}
	if err := report.Err(); err != nil {
		return fmt.Errorf("missing required schema: %w", err)
	}
	return nil
}
```

Call `ExportTrailContract("contract.json")` when creating the deployment bundle. Call `CheckTrailContract(ctx, engine, "contract.json")` against a primary-only engine after applying the migration. Using a primary-only connection avoids mistaking replica lag for an unapplied change. When your application has several databases, generate a separate contract for the models assigned to each one.

## Know where the verifier looks

| Dialect name | Metadata source |
| --- | --- |
| `sqlite` | `sqlite_master` followed by `PRAGMA table_info` for each table |
| `mysql` | `information_schema.columns` for `DATABASE()` |
| Other names | The PostgreSQL-style `information_schema.columns` query for `current_schema()` |

SQL generation across 21 dialects does not imply an introspection implementation for every engine. For a new target, run a check that intentionally references a missing column before depending on this gate. Compare the connected schema with the schema where your migration ran. An application using a custom search path may query data outside the verifier's current schema.

A successful column check is one part of the release. For a new unique index, also attempt two writes with the same value in a disposable database. For [row-level security](/docs/orm-data/row-security), make reads as the real application role with two distinct test tenants.

## Exercise an incomplete catalog

Save `contract_test.go` and run `go test -v contract_test.go`. The executor below supplies a catalog response resembling the two columns that the PostgreSQL metadata query reads. The test changes only the reported columns between checks.

```go
package example_test

import (
    "context"
    "testing"

    "github.com/nuulabhq/goforest/datalake"
    "github.com/nuulabhq/goforest/orm"
)

type Trail struct { ID int64; Name string }

type catalog struct {
    orm.Executor
    columns [][]any
}
func (c *catalog) Query(context.Context, string, ...any) (orm.Rows, error) {
    return datalake.NewResultSet([]string{"table_name", "column_name"}, c.columns), nil
}

func TestRequiredColumns(t *testing.T) {
    source := &catalog{columns: [][]any{{"trails", "id"}}}
    engine := orm.New(source, orm.PostgresDialect{})
    contract, err := engine.BuildContract(Trail{})
    if err != nil { t.Fatal(err) }
    report, err := engine.VerifyContract(t.Context(), contract)
    if err != nil { t.Fatal(err) }
    missing := report.MissingColumns["trails"]
    if report.Valid || report.Err() == nil || len(missing) != 1 || missing[0] != "name" {
        t.Fatal(report)
    }
    t.Log(report.Err())
    source.columns = append(source.columns, []any{"trails", "name"})
    fixed, err := engine.VerifyContract(t.Context(), contract)
    if err != nil { t.Fatal(err) }
    if err := fixed.Err(); err != nil { t.Fatal(err) }
}
```

There are two ways to fail. A non-nil error from `VerifyContract` means verification could not complete, perhaps because the account cannot query metadata. A successful metadata read can return a report with `Valid == false`. Call `report.Err()` or inspect `MissingTables` and `MissingColumns` before allowing the process to serve traffic. Checking only the returned Go error would have missed the first failure.

## Carry the contract through deployment

Generate a reviewable artifact with [ExportContractJSON](/reference/orm#Engine.ExportContractJSON). Use [ParseContractJSON](/reference/orm#ParseContractJSON) to read that same contract in a deployment check. For a process that already imports all model types, `VerifyModels` performs both steps in memory. Use a bounded context and the account and schema your application actually uses.

Run additive changes before starting binaries that require the new column. When a deployment reports a missing table, confirm the selected catalog and search path before changing anything. If the migration has already run, check the visibility of metadata to the application role. Record the contract hash and the missing names with the deployment revision. You can then reproduce exactly which expectation failed.

## Cover the live boundary

The fixture proves how Forest interprets rows. It cannot detect a metadata query unsupported by the target database. Run the same check with the real driver in staging and an intentionally incomplete scratch schema. Include a known row with an incompatible value to cover decoding separately. See `go test ./orm -run TestORMDataContractExportAndLiveDBVerification -v` for the checkout's export and verification regression test.
