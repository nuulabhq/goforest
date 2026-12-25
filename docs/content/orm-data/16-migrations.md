# Plan migrations and detect drift

Add a column to an existing table, review the SQL generated from two model snapshots and work through a checksum mismatch during deployment.

## Separate a proposed schema from installed history

Suppose the park wants an optional inspection note on each trail. An old binary has to keep serving traffic during deployment. Adding a nullable column first lets old writers continue. Release the code that understands the note, backfill where necessary, and enforce stronger constraints only after every writer can satisfy them.

[Snapshot](/reference/orm#Engine.Snapshot) derives a schema from the Go types and the engine's dialect. It does not inspect a running server. [DiffSchemas](/reference/orm#Engine.DiffSchemas) compares snapshots for additions such as tables, columns and indexes. A rename, a data conversion or a constraint change needs an explicit plan. Inspect the actual database before treating an empty diff as proof of compatibility.

## Define a release migration

Assume the existing `trails` table has a versioned migration in your history. Add the following PostgreSQL change to that ordered list. Keep the reviewed SQL in the release so later refactors of the model cannot change a migration that has already been applied.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest/orm"
)

func TrailMigrations(engine *orm.Engine, earlier []orm.Migration) *orm.Migrator {
	changes := append([]orm.Migration(nil), earlier...)
	changes = append(changes, orm.Migration{
		Version: "20260402_001",
		Name:    "inspection_note",
		Up:      []string{`ALTER TABLE "trails" ADD COLUMN "note" TEXT`},
		Down:    []string{`ALTER TABLE "trails" DROP COLUMN "note"`},
	})
	return orm.NewMigrator(engine, changes...)
}

func ApplyTrails(ctx context.Context, m *orm.Migrator) ([]string, error) {
	if _, err := m.DryRun(ctx); err != nil {
		return nil, err
	}
	return m.Up(ctx)
}
```

Run `m.DryRun(ctx)` before approving the release. In v0.6.0, `Status` and `DryRun` read from the primary and issue no DDL. For PostgreSQL, SQLite and MySQL they treat absent history as an empty set. A metadata query error stops the preview. A SQLite driver may create the file when connecting, so use `mode=ro` for an existing read-only file. Applications pinned to v0.5.0 can initialize history during preview.

## Choose a migration runner

Use a dedicated release job with a context deadline. In v0.6.0, both `Up` and `Rollback` acquire the same lock before creating or reading history. A second process applying the same versions waits, then reads the committed result. A preview takes no lock, so always inspect the actual result of applying the migration.

| Engine and adapter | Coordination | Failure and recovery |
| --- | --- | --- |
| PostgreSQL through `NewPGX`, `NewPGXPool` or `NewSQL` | Transaction advisory lock for the database | One transaction covers the batch. A failed version rolls it back. Use statements allowed inside a transaction. |
| SQLite through `NewSQL` | `BEGIN IMMEDIATE` reserves the file for writing | One transaction covers the batch. Configure the driver’s busy timeout for contention, for example `?_pragma=busy_timeout(5000)` with modernc SQLite. |
| MySQL through `NewSQL` | `GET_LOCK` on the same connection as the migration, with a 30-second wait | A transaction per version. DDL can commit implicitly. Check both schema and history before retrying. Enable `parseTime=true`. |
| Other dialects and custom executors | Calls sharing one `*orm.Engine` serialize in process | Coordinate separate processes externally. A missing history table can produce a read error on other dialects. Verify DDL support on the target database. |

Run SQLite and MySQL migrations outside an existing application transaction. Avoid SQL that manually starts or ends transactions. Use one release job for a given database even with locking. Two separate rollback commands each revert the latest remaining versions.

## Interpret the deployment result

If only the new column was pending, a successful [Up](/reference/orm#Migrator.Up) returns `["20260402_001"]`. The second run returns no versions. On error, inspect `Status` and the live schema before retrying. For example, a MySQL migration can add a column and then fail before writing its checksum. Blindly replaying the change may fail because the column already exists.

To make the change observable to application code, add `Note *string` to the mapped model. Existing rows scan to nil until an inspection writes a value. If you later require this field, backfill in bounded batches, measure the number of remaining nulls and update every writer before introducing a non-null constraint.

A rollback is another database change. Review `Down` as carefully as `Up`. The SQL in this example permanently deletes the notes column, so only run it against an environment where the data can be discarded or restored.

## Review a small additive change

Save `migration_test.go` and run `go test -v migration_test.go`. Both types map to the same underlying table. Leaving out `TableName` would compare two different inferred table names.

```go
package example_test

import (
    "strings"
    "testing"

    "github.com/nuulabhq/goforest/orm"
)

type Before struct { ID int64 `orm:"primaryKey"` }
type After struct {
    ID int64 `orm:"primaryKey"`
    Note *string
}
func (Before) TableName() string { return "trails" }
func (After) TableName() string { return "trails" }

func TestInspectionChange(t *testing.T) {
    db := orm.New(nil, orm.PostgresDialect{})
    prev, err := db.Snapshot(Before{})
    if err != nil { t.Fatal(err) }
    next, err := db.Snapshot(After{})
    if err != nil { t.Fatal(err) }
    plan := db.DiffSchemas(prev, next)
    if len(plan.UpStatements) != 1 ||
        !strings.Contains(plan.UpStatements[0], `ALTER TABLE "trails" ADD COLUMN "note"`) {
        t.Fatal(plan.UpStatements)
    }
    change := orm.Migration{
        Version: "002", Name: "inspection_note",
        Up: plan.UpStatements, Down: plan.DownStatements,
    }
    t.Log(change.Up, change.Down)
    recorded := change.Checksum()
    change.Up = []string{change.Up[0] + " "}
    if change.Checksum() == recorded { t.Fatal("changed SQL went undetected") }
}
```

The log includes a matching drop-column operation. That operation loses any inspection notes entered after rollout. It may be safer to roll back just the application and keep the extra column.

## Prepare the release

1. Review and save the exact ordered SQL once. A snapshot contains maps whose iteration order may vary. Generating SQL anew at every startup can reorder statements.
2. Assign unique, consistently padded version strings. [NewMigrator](/reference/orm#NewMigrator) sorts versions lexically, so `010` follows `009`.
3. On a disposable copy of your target engine, inspect `Status(ctx)` and `DryRun(ctx)`. Check pending statements and investigate unexpected history before applying anything.
4. Run `Up(ctx)` once with a designated migrator. Check the transaction behavior in the support matrix above. Inspect both the returned versions and error if a later migration fails.
5. Read an old row, write a new note and run both application versions against the updated schema.

## Handle checksum drift

When `errors.Is(err, orm.ErrMigrationDrift)` is true, compare the applied version with the SQL shipped in the original release. The checksum covers the exact `Up` statements including whitespace. Restore the original migration and add a separately versioned correction. Editing the history record would hide the mismatch. A manual change directly to the database can leave this checksum untouched. Use [schema verification](/docs/compatibility/schema-contracts) for that separate problem.

Run `go test ./orm -run TestMigratorUpRollbackDriftAndDryRun -v` in a Forest checkout for a full apply, repeat, rollback and checksum exercise with a test executor.


## Run the storage checks

From `examples`, run `go test -race -count=1 ./integration` for a temporary SQLite file. The service tests also run when their environment variables are set. Use disposable databases only. The SQL tests create and remove a unique PostgreSQL schema and a unique MySQL database. The Redis test uses a unique key to simulate a worker exiting before it completes a request.

| Environment variable | Test target |
| --- | --- |
| `FOREST_TEST_POSTGRES_URL` | PostgreSQL URL with schema creation privileges |
| `FOREST_TEST_MYSQL_DSN` | MySQL DSN with permission to create and drop a test database |
| `FOREST_TEST_REDIS_URL` | Redis connection URL for lease expiry and receipt replay |
| `FOREST_REQUIRE_BACKENDS=1` | Fail if any service setting is missing, as in CI |

The SQL tests preview an empty database, race two independent pools, detect checksum drift, force a write failure and retry from another connection. CI also runs the PostgreSQL queue, memory, snapshot and pagination tests against PostgreSQL with pgvector.
