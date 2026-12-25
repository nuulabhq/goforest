# Query Parquet and table snapshots

Reproduce yesterday's trail counts by pinning the input, then compare how Forest renders file scans and historical queries for different engines.

## Decide what identifies the dataset

A Parquet file gives the engine a physical source to scan. A glob such as `events/*.parquet` describes whatever files match at execution time. A table snapshot identifies a particular state of a managed dataset. Those choices matter when reports need to be reproducible.

For a one-off audit of an immutable export, a versioned file path can be enough. For a daily dashboard built from a changing table, persist the engine, catalog, table identifier, selected snapshot and report parameters alongside the result. Retention rules in the target system determine whether that snapshot can still be read later.

## Pin a report to one Iceberg snapshot

Use the REST catalog to resolve the dataset once. Store the returned table UUID and snapshot ID with the report. When the same report runs again, reuse the recorded snapshot. Resolving the current snapshot on every attempt can produce a different report.

```go
package example

import (
	"context"
	"errors"
	"strconv"

	"github.com/nuulabhq/goforest/datalake"
	"github.com/nuulabhq/goforest/orm"
)

type Visit struct {
	ID   int64
	Park string
}

type Input struct {
	TableUUID  string
	SnapshotID int64
}

func CurrentVisits(ctx context.Context, catalog *datalake.IcebergRESTClient) (Input, error) {
	table, err := catalog.LoadTable(ctx, "parks", "visits")
	if err != nil {
		return Input{}, err
	}
	meta := table.Metadata
	if meta.TableUUID == "" || meta.CurrentSnapshotID <= 0 {
		return Input{}, errors.New("visits table has no current snapshot")
	}
	return Input{TableUUID: meta.TableUUID, SnapshotID: meta.CurrentSnapshotID}, nil
}

func PreviewSnapshot(ctx context.Context, engine *orm.Engine, input Input, park string) ([]Visit, error) {
	if input.TableUUID == "" || input.SnapshotID <= 0 {
		return nil, errors.New("missing report input")
	}
	if engine.Dialect().Name() != "trino" {
		return nil, errors.New("expected the configured Trino engine")
	}
	version := strconv.FormatInt(input.SnapshotID, 10)
	return orm.Query[Visit](engine).AsOfVersion(version).
		WhereEq("park", park).OrderBy("id", orm.Asc).Limit(25).All(ctx)
}
```

Point the [Trino engine](/docs/databases-datalakes-nosql/warehouses) at the same Iceberg catalog and the `parks` schema. Verify the saved UUID against that table's current metadata before replaying an old report. A new table can reuse the old name. The query selects the version using the numeric snapshot ID. The UUID is for application-level identity checks and is absent from the SQL.

[AsOfVersion](/reference/orm#QueryBuilder.AsOfVersion) and `AsOfTimestamp` replace each other on a builder. Call only the one your report requires. For an unsupported operation, the generator can omit the time clause. An explicit dialect check here prevents a silent fall back to current data when the engine is changed.

## Preview an immutable export

For a DuckDB executor configured to read a known Parquet file, supply an explicit projection when the source is a table function.

```go
rows, err := orm.FromParquet[Visit](duck, "s3://reports/visits/2026-04-02.parquet").
    Select("id", "park").WhereEq("park", "cedar").OrderBy("id", orm.Asc).
    Limit(25).All(ctx)
```

A default model projection can qualify columns with `visits.`, even though the table function has no such alias. Selecting the two file columns avoids relying on that qualifier. For an audit, compare the object version or immutable object key against the recorded input before downloading results.

## Compile the source and time clause

Save `snapshot_test.go` and run `go test -v snapshot_test.go`. These checks compile SQL only. They never download a file or require an object store.

```go
package example_test

import (
    "strings"
    "testing"
    "time"

    "github.com/nuulabhq/goforest/orm"
)

type Visit struct {
    ID int64
    Park string
}
func (Visit) TableName() string { return "visits" }

func TestReportInputs(t *testing.T) {
    duck := orm.New(nil, orm.DuckDBDialect{})
    files, args := orm.FromParquet[Visit](duck, "s3://demo/visits/*.parquet").
        WhereEq("park", "cedar").ToSQL()
    if !strings.Contains(files, "read_parquet(") || len(args) != 1 || args[0] != "cedar" {
        t.Fatal(files, args)
    }
    ice := orm.New(nil, orm.IcebergDialect{})
    version, _ := orm.Query[Visit](ice).AsOfVersion("731").ToSQL()
    if !strings.Contains(version, "FOR VERSION AS OF 731") { t.Fatal(version) }
    delta := orm.New(nil, orm.DatabricksDialect{})
    other, _ := orm.Query[Visit](delta).AsOfVersion("731").ToSQL()
    if !strings.Contains(other, "VERSION AS OF 731") { t.Fatal(other) }

    at := time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC)
    historical, _ := orm.Query[Visit](ice).AsOfTimestamp(at).ToSQL()
    if !strings.Contains(historical, "2026-04-02T00:00:00Z") { t.Fatal(historical) }
    t.Log(files, args, version, other, historical)
}
```

The first query binds the park as an argument. The file path and version are part of the generated source expression. Choose those from trusted application configuration or a catalog of authorized datasets. Do not pass an arbitrary HTTP query parameter to `FromSource`, which accepts a raw expression.

## Move from a snapshot to a report

1. Resolve the dataset in the correct catalog and namespace. [Iceberg REST](/reference/datalake#NewIcebergREST) can inspect metadata. A query engine still has to execute the read.
2. Use a supported version or UTC timestamp for that engine. A snapshot ID in one table has no implied meaning in another. Log the compiled query without credentials.
3. Confirm the runtime has access to the files and the required format extensions. Run a narrow projection with a partition filter before requesting the complete report.
4. Compare a known count from the pinned input with a current read. Add a row in a disposable fixture and repeat. The pinned result should stay constant while the current count changes.

## Troubleshoot an expensive scan

A small result can require a large scan. Examine file count, partition pruning and selected columns in the engine's plan. A row limit does not prove the engine read fewer bytes. If the query fails on a missing snapshot, surface that fact to the report owner. Retrying against the latest table would silently change the question.

See [tested SQL syntax by dialect](/docs/compatibility#sql-dialects), the [ETL pipeline](/examples/18_data_etl_pipeline) and the checkout test `go test ./orm -run TestTimeTravelExternalScansAndPaginationSQL -v`.
