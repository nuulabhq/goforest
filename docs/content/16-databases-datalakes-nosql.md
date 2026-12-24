# Universal Databases, Data Lakes & NoSQL

Forest is **100% pure Go (zero CGo)** and supports every major **relational database**, **distributed SQL database**, **cloud data warehouse**, **open data lakehouse**, **edge SQL database**, and **NoSQL / document / search / time-series store** through a single consistent API.

---

## 1. All 21 Built-in SQL, Warehouse & Lakehouse Dialects (`orm/`)

Pass any dialect to `orm.New(...)`, `orm.NewSQL(sqlDB, dialect)`, or resolve automatically from any driver/provider name via `orm.DialectFor(name)` / `orm.OpenSQL(driver, dsn)`:

| Category | Dialects & Aliases | Highlights |
| --- | --- | --- |
| **Relational & Distributed SQL** | `postgres` (`pgx`, `neon`, `supabase`, `timescaledb`, `alloydb`, `citus`, `aurora`), `cockroachdb` (`crdb`), `sqlite` (`sqlite3`), `turso` (`libsql`), `d1`, `mysql` (`planetscale`, `vitess`, `singlestore`), `mariadb`, `tidb`, `mssql` (`sqlserver`, `azuresql`), `oracle` (`oci`, `godror`) | Native quoting (`"`, `` ` ``, `[...]`), placeholders (`$1`, `?`, `@p1`, `:1`), `IDENTITY`/`SERIAL`/`AUTOINCREMENT`, `OFFSET ... ROWS FETCH NEXT` for MSSQL/Oracle, `ON CONFLICT` / `ON DUPLICATE KEY`. |
| **Cloud Warehouses & OLAP** | `snowflake`, `bigquery` (`bq`), `redshift`, `clickhouse` (`ch`), `duckdb` (`motherduck`), `doris` (`starrocks`) | `VARIANT` / `SUPER` / `JSON`, `Array(Float32)` & `FLOAT[N]` vectors, `ENGINE = MergeTree()`, `DISTKEY`/`SORTKEY`, `PARTITION BY`, `CLUSTER BY`, `DISTRIBUTED BY HASH`. |
| **Open Data Lakes & Federated Engines** | `databricks` (`deltalake`, `delta`, `spark`), `iceberg`, `trino` (`presto`), `athena`, `hive` (`hudi`) | `USING DELTA`, `USING iceberg` (`format-version = 2`), `USING hudi`, `STORED AS PARQUET`, `WITH (format = 'PARQUET', external_location = 's3://...')`, snapshot & timestamp **Time Travel**. |

### Lakehouse Time Travel, External Parquet/Iceberg/Delta Scans & DDL

```go
// Time-travel snapshot & timestamp queries (Iceberg, Delta Lake, Databricks, Snowflake, BigQuery, Trino, Athena):
events, err := orm.Query[Event](eng).
	AsOfVersion("987654321").
	Where("tenant_id = ?", "acme").
	All(ctx)

historical, err := orm.Query[Event](eng).
	AsOfTimestamp(time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)).
	Limit(100).
	All(ctx)

// Query Parquet, CSV, JSON, Delta, or Iceberg files directly (DuckDB, ClickHouse, Databricks):
rows, err := orm.FromParquet[Event](duckEng, "s3://analytics-lake/events/*.parquet").
	Where("amount > ?", 100).
	OrderBy("created_at", orm.Desc).
	All(ctx)

// Generate dialect-native lakehouse DDL:
ddl, err := eng.GenerateLakeDDL(Event{}, orm.LakeTableOptions{
	Format:      "DELTA",
	Location:    "s3://analytics-lake/events",
	PartitionBy: []string{"tenant_id"},
	ClusterBy:   []string{"created_at"},
})
```

---

## 2. Pure-Go HTTP / SigV4 Data Lake & Warehouse Executors (`datalake/`)

Package `github.com/nuulabhq/goforest/datalake` implements `orm.Executor` directly over each platform's official HTTP/REST wire protocol — **zero CGo, zero ODBC, zero bloated SDKs**:

| Platform | Constructor | Protocol |
| --- | --- | --- |
| **ClickHouse** | `datalake.OpenClickHouseEngine(cfg)` | Native HTTP `FORMAT JSONCompact` |
| **Snowflake** | `datalake.OpenSnowflakeEngine(cfg)` | SQL REST API v2 (`/api/v2/statements` + async polling) |
| **Databricks SQL / Delta Lake** | `datalake.OpenDatabricksEngine(cfg)` | Statement Execution API v2.0 (`/api/2.0/sql/statements` + polling) |
| **Google BigQuery** | `datalake.OpenBigQueryEngine(cfg)` | REST API v2 (`/bigquery/v2/projects/{project}/queries`) |
| **Trino / Presto** | `datalake.OpenTrinoEngine(cfg)` | Native HTTP `/v1/statement` `nextUri` streaming |
| **AWS Athena** | `datalake.OpenAthenaEngine(cfg)` | Pure-Go AWS SigV4 `StartQueryExecution` / `GetQueryResults` |
| **Turso / libSQL** | `datalake.OpenTursoEngine(cfg)` | Hrana v2 HTTP `/v2/pipeline` |
| **Cloudflare D1** | `datalake.OpenCloudflareD1Engine(cfg)` | Cloudflare D1 REST `/d1/database/{id}/query` |
| **Apache Iceberg REST Catalog** | `datalake.NewIcebergREST(cfg)` | Iceberg OpenAPI (`ListNamespaces`, `ListTables`, `LoadTable`, `DropTable`) |

```go
// Example: query Databricks Delta Lake or AWS Athena with Forest's typed ORM!
eng := datalake.OpenDatabricksEngine(datalake.DatabricksConfig{
	Host:        os.Getenv("DATABRICKS_HOST"),
	Token:       os.Getenv("DATABRICKS_TOKEN"),
	WarehouseID: os.Getenv("DATABRICKS_WAREHOUSE_ID"),
	Catalog:     "main",
	Schema:      "analytics",
})

// Use the exact same typed QueryBuilder, Repositories, Guardrails & Multi-DB ConnectionsModule:
topOrders, err := orm.Query[OrderFact](eng).
	AsOfVersion("42").
	Where("region = ?", "us-east").
	Limit(50).
	All(ctx)
```

---

## 3. Unified NoSQL, Document, Search & Time-Series Stores (`nosql/`)

Package `github.com/nuulabhq/goforest/nosql` provides a generic, type-safe `nosql.Collection[T]`, `nosql.Module(store)`, and `nosql.ForCollection[T](name)` DI injection across 8 pure-Go backends:

| Store | Constructor | Wire Protocol |
| --- | --- | --- |
| **In-Memory** | `nosql.NewMemoryStore()` | Thread-safe in-memory filter/sort/pagination |
| **Redis JSON** | `nosql.NewRedisStore(redisClient)` | Redis Hash JSON documents |
| **AWS DynamoDB** | `nosql.NewDynamoDB(cfg)` | Pure-Go AWS SigV4 JSON-RPC (`PutItem`/`GetItem`/`Scan`/`DeleteItem`) |
| **Elasticsearch / OpenSearch** | `nosql.NewElasticsearch(cfg)` | REST `_doc`, `_search`, `_count` |
| **Google Cloud Firestore** | `nosql.NewFirestore(cfg)` | REST v1 documents & `:runQuery` |
| **Apache CouchDB / Cloudant** | `nosql.NewCouchDB(cfg)` | REST + Mango `_find` + automatic `_rev` delete |
| **MongoDB Atlas Data API** | `nosql.NewMongoDataAPI(cfg)` | HTTP Data API (`replaceOne`/`findOne`/`find`/`deleteOne`) |
| **InfluxDB v2 / v3** | `nosql.NewInfluxDB(cfg)` | Line Protocol `/api/v2/write` + Flux `/api/v2/query` |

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

**Previous**: [Reliability & Standalone Apps](15-reliability-standalone.md) · **Home**: [Getting Started](01-getting-started.md)
