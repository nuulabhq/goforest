# Database compatibility and tested operations

Check which operations Forest verifies for each backend and build a deployment check for the query your application actually runs.

This guide covers **Forest v0.6.1 with Go 1.26.0 or newer**. The expanded dialect registry, HTTP executors and document adapters arrived in [v0.4.0](/docs/upgrading). Start by identifying whether your application relies on SQL generation, a transport protocol or a particular storage behavior.

| If you need to… | Start with | What the checks prove |
| --- | --- | --- |
| Build a query or a migration | [SQL dialects](#sql-dialects) | Forest generates SQL text and arguments for a model. |
| Run SQL over HTTP or inspect a catalog | [HTTP engines and catalogs](#http-engines-and-catalogs) | Local HTTP fixtures exercise request and response handling. |
| Store documents, search or write metrics | [Document stores and time series](#document-stores-and-time-series) | A local store, emulator or HTTP fixture exercises the listed operations. |

These checks run without cloud credentials. They leave server versions, account permissions, network behavior and production data volumes unverified. For setup examples, see [Databases and data lakes](/docs/databases-datalakes-nosql) or [try the SQL playground](/playground?tab=orm).

## SQL dialects

[Test pagination and argument order](/docs/compatibility/driver-matrix) across three dialects.

All 21 rows have a **SQL generation** check. The [dialect suite](https://github.com/nuulabhq/goforest/blob/v0.6.1/orm/dialects_extended_test.go) resolves each canonical name and requires nonempty DDL for a model with JSON, a vector and a timestamp. The table lists additional assertions where available, including [expression tests](https://github.com/nuulabhq/goforest/blob/v0.6.1/orm/orm_test.go). An alias selects SQL syntax. It grants no additional test coverage.

| Dialect | Connection needed to execute | Verified output | Check before deploying |
| --- | --- | --- | --- |
| `postgres` | pgx pool or SQL driver such as `pgx` | Numbered arguments, `ILIKE`, soft-delete predicate | Check extensions separately for vector columns. |
| `sqlite` | SQL driver registered as `sqlite` or `sqlite3` | `LOWER` on both sides of a case-insensitive match | Verify the SQLite version and build options embedded in your driver. |
| `mysql` | MySQL SQL driver | Backtick quoting and `?` parameter | Check generated DDL against the server's SQL mode. |
| `cockroachdb` | PostgreSQL-compatible driver with explicit dialect | `crdb` alias and DDL | Choosing `pgx` alone selects PostgreSQL syntax. |
| `mariadb` | MySQL-compatible driver with explicit dialect | DDL | Forest signals support for `RETURNING`. Verify each write form on your server. |
| `tidb` | MySQL-compatible driver with explicit dialect | DDL | The check does not execute a distributed transaction. |
| `mssql` | SQL Server driver such as `sqlserver` | `IDENTITY` and `OFFSET @p2 ROWS FETCH NEXT @p3 ROWS ONLY` | Use a deterministic order for pages. |
| `oracle` | Oracle driver such as `godror` | `:2` and `:3` pagination, `VECTOR(1536, FLOAT32)` | Verify vector syntax and any client libraries required by your driver. |
| `turso` | Hrana HTTP engine or compatible SQL driver | `libsql` alias and DDL | HTTP query coverage is separate from schema changes. |
| `d1` | Cloudflare D1 HTTP engine | DDL | Test migrations against a disposable D1 database. |
| `clickhouse` | ClickHouse HTTP engine or SQL driver | MergeTree options, partitioning and S3 Parquet scan SQL | Scanning a file also requires access from the server. |
| `duckdb` | DuckDB SQL driver | `read_parquet` and `iceberg_scan` expressions | Verify available extensions and storage credentials. |
| `snowflake` | Snowflake HTTP engine or SQL driver | `AT(TIMESTAMP …)` expression | Verify retention and access to historical data. |
| `bigquery` | BigQuery HTTP engine or SQL driver | Time travel, `PARTITION BY` and `CLUSTER BY` | Set the dataset location and check partition expressions. |
| `redshift` | Compatible SQL driver with explicit dialect | `SUPER`, `DISTKEY` and `SORTKEY` | Using a PostgreSQL driver alone selects the wrong DDL. |
| `doris` | Compatible SQL driver with explicit dialect | Duplicate key and hash distribution with 32 buckets | `starrocks` selects the same generator. Validate the target server's syntax. |
| `databricks` | Databricks HTTP engine or SQL driver | `USING DELTA`, table properties and `VERSION AS OF 42` | Verify the table format and availability of the snapshot. |
| `iceberg` | SQL engine configured to read the table | Snapshot and timestamp predicates, format version 2 DDL | The REST catalog only manages metadata. Match the SQL to the engine. |
| `trino` | Trino HTTP engine or SQL driver | `presto` alias and DDL | Connector capabilities determine which writes succeed. |
| `athena` | Athena HTTP engine or SQL driver | Parquet format, external location and partition array | Check the workgroup's query output location and permissions. |
| `hive` | Hive-compatible SQL engine | `USING hudi` with a location | `hudi` selects Hive syntax. Check the engine's table provider. |

### Choose the right driver

[OpenSQL](/reference/orm#OpenSQL) passes the same name to [DialectFor](/reference/orm#DialectFor) and `database/sql`. Register a matching driver in the application. For example, a blank import of `github.com/jackc/pgx/v5/stdlib` registers `pgx`. To share a driver across dialects, open a pool once and pass it to [NewSQL](/reference/orm#NewSQL). This function accepts an existing `*sql.DB` connected to CockroachDB and reads a known record from the `parks` table. It verifies a projection and value against an actual target, leaving pool ownership with the application.

```go
package example

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/nuulabhq/goforest/orm"
)

type Park struct {
	ID   int64 `orm:"primaryKey"`
	Name string
}

func CheckPark(ctx context.Context, db *sql.DB, id int64, want string) error {
	dialect, err := orm.DialectFor("cockroachdb")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	engine := orm.NewSQL(db, dialect)
	row, err := orm.NewRepository[Park](engine).FindByID(ctx, id)
	if err != nil {
		return fmt.Errorf("lookup park %d: %w", id, err)
	}
	if row.Name != want {
		return fmt.Errorf("park %d returned %q, expected %q", id, row.Name, want)
	}
	return nil
}
```

Seed a known row in a disposable application schema. Calling `CheckPark(ctx, pool, 7, "Cedar")` should return nil when park 7 is Cedar. An absent record, an incompatible column type and an unexpected value are different failures. Preserve the wrapped error for diagnostics. Closing the engine would close its shared SQL pool, so the owner closes it after all checks. For driver and dialect errors, see [Troubleshooting](/docs/troubleshooting).

A successful read leaves other operations untested. Follow the [driver matrix exercise](/docs/compatibility/driver-matrix) for paginated reads. If your application writes, repeat the exact [upsert](/docs/orm-data/batch-upsert), [locking](/docs/orm-data/row-locking) or [migration](/docs/orm-data/migrations) sequence it depends on.

## HTTP engines and catalogs

The [datalake package](/reference/datalake) has eight HTTP query engines and one catalog client. Each row has an **HTTP fixture** in the [protocol tests](https://github.com/nuulabhq/goforest/blob/v0.6.1/datalake/datalake_test.go). Supply the relevant configuration to its constructor. These clients do not need a `database/sql` driver.

| Service | Configuration for the tested path | Verified operation | Boundary |
| --- | --- | --- | --- |
| [ClickHouse](/reference/datalake#OpenClickHouseEngine) | Endpoint, database, username and password | Filter metrics and decode `JSONCompact` rows | The decoder expects that response format. |
| [Snowflake](/reference/datalake#OpenSnowflakeEngine) | Account endpoint, token, warehouse and database | Submit, poll after HTTP 202 and read `First` | No retrieval of additional result partitions. |
| [Databricks SQL](/reference/datalake#OpenDatabricksEngine) | Host, token, warehouse ID, catalog and schema | Submit a versioned query, poll and decode rows | Reads the inline data array. Further result chunks need separate handling. |
| [BigQuery](/reference/datalake#OpenBigQueryEngine) | Project, dataset and access token or token source | Decode a synchronous query result | No job polling or subsequent page fetch. |
| [Trino](/reference/datalake#OpenTrinoEngine) | Endpoint, user, catalog and schema | Follow `nextUri` and combine two pages | The executor buffers the pages before returning rows. |
| [Athena](/reference/datalake#OpenAthenaEngine) | Region, AWS credentials, database and output location | Check signing header, start query, poll status and fetch results | Reads one result page. The fixture cannot validate real credentials. |
| [Turso](/reference/datalake#OpenTursoEngine) | Database URL and auth token | Decode a Hrana v2 pipeline result | Reads the first statement result. |
| [Cloudflare D1](/reference/datalake#OpenCloudflareD1Engine) | Account ID, database ID and API token | Decode rows from a D1 REST query | The fixture exercises a single result set. |
| [Iceberg REST](/reference/datalake#NewIcebergREST) | Catalog URI and bearer token | List namespaces and tables, load metadata and drop a fixture table | No data scan. Use a query engine to read table rows. |

For ClickHouse, Snowflake, Databricks, BigQuery, Trino and Athena, Forest [interpolates arguments into SQL text](https://github.com/nuulabhq/goforest/blob/v0.6.1/datalake/rows.go) before submission. Keep SQL expressions, table names and file locations under application control. Check the [warehouse](https://github.com/nuulabhq/goforest/blob/v0.6.1/datalake/warehouses.go) and [federated](https://github.com/nuulabhq/goforest/blob/v0.6.1/datalake/federated.go) clients before relying on pagination or streaming for large results.

## Document stores and time series

The first seven adapters implement [nosql.Store](/reference/nosql#Store). The last row has its own time-series API. The [repository tests](https://github.com/nuulabhq/goforest/blob/v0.6.1/nosql/nosql_test.go) cover the in-memory implementation and HTTP fixtures. Redis has a separate [emulator check](#check-redis-locally) below.

| Backend | Connection | Verified operation and level | Boundary |
| --- | --- | --- | --- |
| [Memory](/reference/nosql#NewMemoryStore) | No external service | **Local** collection injection, put, get, filtered sort, count, delete and missing key | Documents live only in that store instance. |
| [Redis](/reference/nosql#NewRedisStore) | `*redis.Client` from go-redis v9 | **Emulated** put, get, filtered find and delete | `Find` reads the entire hash. The caller closes the client. |
| [DynamoDB](/reference/nosql#NewDynamoDB) | Region, AWS credentials and table | **HTTP** signed put, get and paged scans in the checkout | `Find` follows scan keys until the filtered page fills. Sorting and counting read the entire table. The published v0.6.1 adapter stops after a single scan. |
| [Elasticsearch or OpenSearch](/reference/nosql#NewElasticsearch) | Endpoint, API key and index | **HTTP** put and filtered search | The fixture exercises one search response. Check index mappings for term matches. |
| [Firestore](/reference/nosql#NewFirestore) | Project and access token | **HTTP** write then read a string and integer | `Find` applies equality filters locally after the remote limit and offset. |
| [CouchDB or Cloudant](/reference/nosql#NewCouchDB) | Endpoint, username, password and database | **HTTP** put and delete with revision lookup | `Count` counts returned Mango documents. Verify pagination for large sets. |
| [MongoDB Data API](/reference/nosql#NewMongoDataAPI) | Compatible HTTP endpoint, API key, data source and database | **HTTP** replace and find one document | Requires a compatible Data API service. A `mongodb://` connection string cannot be used here. |
| [InfluxDB](/reference/nosql#NewInfluxDB) | Endpoint, organization, bucket and token | **HTTP** check line protocol write and read Flux CSV | Requires the v2 write and Flux query interfaces. It has no collection API. |

### Check Redis locally

This optional test runs a disposable server on loopback with `miniredis`. It exercises the [Redis adapter](https://github.com/nuulabhq/goforest/blob/v0.6.1/nosql/nosql.go) without touching a real Redis database. In a shell at the root of your Forest checkout, create a temporary Go module.

```bash
root=$(pwd)
probe=$(mktemp -d)
cd "$probe"
go mod init sample.org/compatibility
go mod edit -replace github.com/nuulabhq/goforest="$root"
go mod edit -require github.com/nuulabhq/goforest@v0.6.1
go get github.com/alicebob/miniredis/v2@v2.35.0
```

Save this as `redis_test.go` in the temporary directory.

```go
package compatibility

import (
    "errors"
    "testing"

    "github.com/alicebob/miniredis/v2"
    "github.com/nuulabhq/goforest/nosql"
    "github.com/redis/go-redis/v9"
)

func TestRedisStore(t *testing.T) {
    server := miniredis.RunT(t)
    client := redis.NewClient(&redis.Options{Addr: server.Addr()})
    defer client.Close()
    store := nosql.NewRedisStore(client)
    ctx := t.Context()
    if err := store.Put(ctx, "trees", "1", nosql.Document{"name": "Cedar"}); err != nil {
        t.Fatal(err)
    }
    doc, err := store.Get(ctx, "trees", "1")
    if err != nil || doc["name"] != "Cedar" {
        t.Fatalf("get returned %v, %v", doc, err)
    }
    rows, err := store.Find(ctx, "trees", nosql.Query{Filter: map[string]any{"name": "Cedar"}})
    if err != nil || len(rows) != 1 {
        t.Fatalf("find returned %v, %v", rows, err)
    }
    if err := store.Delete(ctx, "trees", "1"); err != nil {
        t.Fatal(err)
    }
    if _, err := store.Get(ctx, "trees", "1"); !errors.Is(err, nosql.ErrNotFound) {
        t.Fatalf("get after delete returned %v", err)
    }
}
```

Run the test. Expect `PASS: TestRedisStore`. It verifies the adapter's hash commands and JSON round trip. Authentication, persistence and cluster routing still need a real Redis instance.

```bash
go mod tidy
go test -count=1 -v -run '^TestRedisStore$' .
cd "$root"
```

## Verify your deployment

[Check the live schema against a model contract](/docs/compatibility/schema-contracts).

Run the repository checks from the Forest root. Expect all three packages to report `ok`.

```bash
go test -count=1 -v ./orm ./datalake ./nosql
```

Before committing to a backend, run your application against an isolated instance with the same version, driver and permissions you intend to deploy.

1. Query a known row with your actual connection. Opening a pool alone cannot confirm connectivity.
2. Read a second page and compare keys and totals. Test a null value, a timestamp and a representative numeric value.
3. If your service writes, insert a disposable record and read it back. Exercise rollback or cleanup using the same operation your service will rely on.
4. Run the migration on disposable data. Record the driver version, server version and operations you actually checked alongside the [application tests](/docs/testing-e2e).
