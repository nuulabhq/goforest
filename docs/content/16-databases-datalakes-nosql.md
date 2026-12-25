# Universal Databases, Data Lakes & NoSQL

Choose a storage API by the operation your application needs, from a transactional booking to a historical report or a document lookup.

| Application task | Forest entry point | First check |
| --- | --- | --- |
| Reserve a campsite and update inventory atomically | [PostgreSQL pool](/docs/databases-datalakes-nosql/postgres-pools) with an [ORM transaction](/docs/orm-data/transactions) | Confirm rollback through the same driver and database version. |
| Render a report from a fixed input | [Snapshot queries](/docs/databases-datalakes-nosql/lakehouse) | Verify the selected table and historical clause. |
| Aggregate a day of visits | [HTTP warehouse engine](/docs/databases-datalakes-nosql/warehouses) | Determine how many result pages the adapter reads. |
| Store a report by ID | [Typed document collection](/docs/databases-datalakes-nosql/documents) | Confirm replacement and filter behavior in the chosen store. |

The [compatibility matrix](/docs/compatibility) distinguishes SQL generation, local fixtures and operations that need deployment checks. The Iceberg REST catalog manages table metadata. The InfluxDB client writes points and reads query results. Neither uses the collection interface.

The examples assume Forest v0.4.0 or newer. Use [the ORM playground](/playground?tab=orm) to compare SQL without connecting to a service. To run the examples below, supply your own models, context and connections.

---

## 1. All 21 Built-in SQL, Warehouse & Lakehouse Dialects (`orm/`)

[Connect a SQL database](/docs/databases-datalakes-nosql/connections) or [compile queries for Parquet and historical snapshots](/docs/databases-datalakes-nosql/lakehouse).

Use [orm.DialectFor(name)](/reference/orm#DialectFor) to resolve a dialect or alias. Pass the result to `orm.NewSQL(sqlDB, dialect)` for an existing connection. To open a new connection with [orm.OpenSQL(driver, dsn)](/reference/orm#OpenSQL), register the matching `database/sql` driver in your application first. A dialect controls SQL generation and does not install a driver.

| Category | Dialects & Aliases | Highlights |
| --- | --- | --- |
| **Relational & Distributed SQL** | `postgres` (`pgx`, `neon`, `supabase`, `timescaledb`, `alloydb`, `citus`, `aurora`), `cockroachdb` (`crdb`), `sqlite` (`sqlite3`), `turso` (`libsql`), `d1`, `mysql` (`planetscale`, `vitess`, `singlestore`), `mariadb`, `tidb`, `mssql` (`sqlserver`, `azuresql`), `oracle` (`oci`, `godror`) | Native quoting (`"`, `` ` ``, `[...]`), placeholders (`$1`, `?`, `@p1`, `:1`), `IDENTITY`/`SERIAL`/`AUTOINCREMENT`, `OFFSET ... ROWS FETCH NEXT` for MSSQL/Oracle, `ON CONFLICT` / `ON DUPLICATE KEY`. |
| **Cloud Warehouses & OLAP** | `snowflake`, `bigquery` (`bq`), `redshift`, `clickhouse` (`ch`), `duckdb` (`motherduck`), `doris` (`starrocks`) | `VARIANT` / `SUPER` / `JSON`, `Array(Float32)` & `FLOAT[N]` vectors, `ENGINE = MergeTree()`, `DISTKEY`/`SORTKEY`, `PARTITION BY`, `CLUSTER BY`, `DISTRIBUTED BY HASH`. |
| **Open Data Lakes & Federated Engines** | `databricks` (`deltalake`, `delta`, `spark`), `iceberg`, `trino` (`presto`), `athena`, `hive` (`hudi`) | `USING DELTA`, `USING iceberg` (`format-version = 2`), `USING hudi`, `STORED AS PARQUET`, `WITH (format = 'PARQUET', external_location = 's3://...')`, snapshot & timestamp **Time Travel**. |

### Lakehouse Time Travel, External Parquet/Iceberg/Delta Scans & DDL

These examples use a Databricks engine named `eng`, a DuckDB engine named `duckEng` and an `Event` model with `tenant_id`, `amount` and `created_at` columns. Use a version or timestamp that exists in your table history. Each snippet is independent. Check its error before using the result.

For a Delta table, select a snapshot by version or query a point in time. On BigQuery, use `AsOfTimestamp`. Its dialect returns an empty clause for `AsOfVersion`, so that form can read current data. Inspect `ToSQL()` to confirm the [time-travel clause](/docs/troubleshooting#a-historical-query-returns-current-data) before executing a historical read.

```go
events, err := orm.Query[Event](eng).
	AsOfVersion("987654321").
	Where("tenant_id = ?", "acme").
	Limit(100).All(ctx)
```

```go
historical, err := orm.Query[Event](eng).
	AsOfTimestamp(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)).
	Limit(100).
	All(ctx)
```

For an external file, [FromParquet](/reference/orm#FromParquet) builds a scan expression using the engine dialect. DuckDB needs access to the object store. Select file columns explicitly. The default model projection can prefix columns with a table name that the scan expression does not provide.

```go
rows, err := orm.FromParquet[Event](duckEng, "s3://analytics-lake/events/*.parquet").
	Select("tenant_id", "amount", "created_at").
	Where("amount > ?", 100).
	OrderBy("created_at", orm.Desc).
	Limit(100).All(ctx)
```

Generate the table definition separately. This returns SQL text for review without modifying the database. See [the DDL tests](https://github.com/nuulabhq/goforest/blob/v0.6.0/orm/dialects_extended_test.go) for the expected clauses.

```go
ddl, err := eng.GenerateLakeDDL(Event{}, orm.LakeTableOptions{
	Format:      "DELTA",
	Location:    "s3://analytics-lake/events",
	PartitionBy: []string{"tenant_id"},
	ClusterBy:   []string{"created_at"},
})
```

---

## 2. Pure-Go HTTP / SigV4 Data Lake & Warehouse Executors (`datalake/`)

[Follow a Trino query across result pages](/docs/databases-datalakes-nosql/warehouses).

The eight `Open…Engine` constructors in [datalake](/reference/datalake) connect the ORM to an HTTP query service. The last entry, `NewIcebergREST`, manages catalog metadata. To run SQL against an Iceberg table, use a query engine that can read it.

| Platform | Constructor | Protocol |
| --- | --- | --- |
| **ClickHouse** | `datalake.OpenClickHouseEngine(cfg)` | Native HTTP `FORMAT JSONCompact` |
| **Snowflake** | `datalake.OpenSnowflakeEngine(cfg)` | SQL REST API v2 (`/api/v2/statements` + async polling) |
| **Databricks SQL / Delta Lake** | `datalake.OpenDatabricksEngine(cfg)` | Statement Execution API v2.0 (`/api/2.0/sql/statements` + polling) |
| **Google BigQuery** | `datalake.OpenBigQueryEngine(cfg)` | REST API v2 (`/bigquery/v2/projects/{project}/queries`) |
| **Trino / Presto** | `datalake.OpenTrinoEngine(cfg)` | HTTP `/v1/statement` with buffered `nextUri` pagination |
| **AWS Athena** | `datalake.OpenAthenaEngine(cfg)` | Pure-Go AWS SigV4 `StartQueryExecution` / `GetQueryResults` |
| **Turso / libSQL** | `datalake.OpenTursoEngine(cfg)` | Hrana v2 HTTP `/v2/pipeline` |
| **Cloudflare D1** | `datalake.OpenCloudflareD1Engine(cfg)` | Cloudflare D1 REST `/d1/database/{id}/query` |
| **Apache Iceberg REST Catalog** | `datalake.NewIcebergREST(cfg)` | Iceberg OpenAPI (`ListNamespaces`, `ListTables`, `LoadTable`, `DropTable`) |

For a Databricks SQL warehouse, pin a Delta version and fetch the largest orders for the selected region. The application supplies the workspace host, warehouse ID, token, catalog and schema through [DatabricksConfig](/reference/datalake#DatabricksConfig). Keep coordinates and credentials together in server configuration. Validate the requested version as a number before compiling SQL.

```go
package example

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/nuulabhq/goforest/datalake"
	"github.com/nuulabhq/goforest/orm"
)

type OrderFact struct {
	ID          int64
	Region      string
	AmountCents int64
}

func TopOrders(ctx context.Context, cfg datalake.DatabricksConfig, version int64, region string) ([]OrderFact, error) {
	if cfg.Host == "" || cfg.WarehouseID == "" || cfg.Token == "" {
		return nil, errors.New("incomplete warehouse connection")
	}
	if version < 0 || region == "" {
		return nil, errors.New("version and region required")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	engine := datalake.OpenDatabricksEngine(cfg)
	defer engine.Close()
	return orm.Query[OrderFact](engine).
		AsOfVersion(strconv.FormatInt(version, 10)).
		WhereEq("region", region).
		OrderBy("amount_cents", orm.Desc).OrderBy("id", orm.Asc).
		Limit(50).All(ctx)
}
```

With version 42, expect a `VERSION AS OF 42` clause on `order_facts`. The secondary ID ordering resolves ties. The adapter reads inline result data and does not automatically fetch every possible external chunk. Validate the response size for your projected columns. A context timeout or failed statement should leave the previous report available until a successful replacement arrives.

To inspect the protocol without connecting to a cloud account, run the local warehouse fixtures.

```bash
go test ./datalake -run 'TestDatabricksSQLPollingWithORM|TestTrinoMultiPageProtocolWithORM' -v
```

---

## 3. Unified NoSQL, Document, Search & Time-Series Stores (`nosql/`)

[Replace and filter typed documents](/docs/databases-datalakes-nosql/documents) with the local store.

The first seven entries implement [nosql.Store](/reference/nosql#Store) for use with `nosql.Collection[T]`, `nosql.Module(store)`, and `nosql.ForCollection[T](name)`. The InfluxDB client uses `WritePoints` and `QueryFlux` for time-series data.

| Store | Constructor | Wire Protocol |
| --- | --- | --- |
| **In-Memory** | `nosql.NewMemoryStore()` | Thread-safe in-memory filter/sort/pagination |
| **Redis hashes** | `nosql.NewRedisStore(redisClient)` | Redis Hash JSON documents |
| **AWS DynamoDB** | `nosql.NewDynamoDB(cfg)` | Pure-Go AWS SigV4 JSON-RPC (`PutItem`/`GetItem`/`Scan`/`DeleteItem`) |
| **Elasticsearch / OpenSearch** | `nosql.NewElasticsearch(cfg)` | REST `_doc`, `_search`, `_count` |
| **Google Cloud Firestore** | `nosql.NewFirestore(cfg)` | REST v1 documents & `:runQuery` |
| **Apache CouchDB / Cloudant** | `nosql.NewCouchDB(cfg)` | REST + Mango `_find` + automatic `_rev` delete |
| **MongoDB Data API** | `nosql.NewMongoDataAPI(cfg)` | HTTP Data API (`replaceOne`/`findOne`/`find`/`deleteOne`) |
| **InfluxDB time-series client** | `nosql.NewInfluxDB(cfg)` | Line Protocol `/api/v2/write` + Flux `/api/v2/query` |

```go
app := forest.New([]*forest.Module{
	nosql.Module(nosql.NewDynamoDB(nosql.DynamoDBConfig{
		Region:          "us-east-1",
		AccessKeyID:     os.Getenv("AWS_ACCESS_KEY_ID"),
		SecretAccessKey: os.Getenv("AWS_SECRET_ACCESS_KEY"),
	})),
	forest.NewModule("catalog").Providers(
		nosql.ForCollection[Product]("products"),
	),
})
```

---

Inside the catalog service, inject `*nosql.Collection[Product]`. Use `Put(ctx, id, product)` for a complete replacement and `Get(ctx, id)` for an exact key lookup. A missing key yields `nosql.ErrNotFound` on adapters supporting that mapping. Treat a successful empty `Find` as an empty list. Before depending on an ordered page, check whether the adapter filters or sorts before applying a remote limit.

Before using a hosted service, try an in-memory collection in the [NoSQL tests](https://github.com/nuulabhq/goforest/blob/v0.6.0/nosql/nosql_test.go) or [check Redis locally](/docs/compatibility#check-redis-locally). See [ORM and data](/docs/orm-data) for models, repositories and migrations.
