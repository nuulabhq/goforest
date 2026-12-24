package orm

import (
	"database/sql"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
)

/* ───────────────────────── Dialect Extension Interfaces ───────────────────────── */

// PaginationDialect is an optional Dialect extension for engines that do not use
// standard `LIMIT ? OFFSET ?` syntax (such as SQL Server and Oracle).
type PaginationDialect interface {
	RenderPagination(limit, offset int, hasLimit, hasOffset bool, argIdx int) (sqlClause string, args []any, nextIdx int)
}

// TimeTravelDialect is an optional Dialect extension for lakehouses and warehouses
// supporting snapshot/version and point-in-time queries (Iceberg, Delta Lake,
// Databricks, Snowflake, BigQuery, Trino, Athena, DuckDB).
type TimeTravelDialect interface {
	TimeTravelVersionClause(version string) string
	TimeTravelTimestampClause(ts time.Time) string
}

// LakeTableOptions configures table-level physical layout options for data lakes
// and analytical warehouses (engine, partitioning, clustering, sort/dist keys,
// storage location, file format, and table properties).
type LakeTableOptions struct {
	Engine      string            // e.g. "MergeTree()", "ReplacingMergeTree()", "DELTA", "ICEBERG"
	Format      string            // e.g. "PARQUET", "ORC", "AVRO", "DELTA", "ICEBERG", "HUDI"
	Location    string            // e.g. "s3://analytics-lake/events/"
	PartitionBy []string          // e.g. []string{"event_date"} or []string{"days(created_at)"}
	ClusterBy   []string          // e.g. []string{"tenant_id", "user_id"}
	OrderBy     []string          // e.g. ClickHouse ORDER BY (...) or Redshift SORTKEY
	DistKey     string            // e.g. Redshift DISTKEY(col) or Doris/StarRocks DISTRIBUTED BY HASH(col)
	Buckets     int               // e.g. Doris/StarRocks BUCKETS 16
	Properties  map[string]string // e.g. TBLPROPERTIES ('format-version'='2')
}

// TableDDLDialect is an optional Dialect extension rendering warehouse / data lake
// CREATE TABLE suffix clauses (USING DELTA, ENGINE = MergeTree(), PARTITIONED BY, etc.).
type TableDDLDialect interface {
	TableSuffix(opts LakeTableOptions) string
}

// ExternalScanDialect is an optional Dialect extension rendering external file or
// lakehouse table scan expressions (Parquet, CSV, JSON, Delta, Iceberg).
type ExternalScanDialect interface {
	ExternalTableExpr(format, uri string) string
}

/* ───────────────────────── Universal Dialect Registry & OpenSQL ───────────────────────── */

// DialectFor returns the matching Dialect for any supported database, data warehouse,
// or data lake name or driver alias (case-insensitive).
//
// Supported names include:
//   - Relational & Distributed SQL: postgres, pgx, cockroachdb, crdb, sqlite, sqlite3,
//     turso, libsql, d1, mysql, mariadb, tidb, mssql, sqlserver, azuresql, oracle, godror
//   - Cloud Warehouses & OLAP: snowflake, bigquery, bq, redshift, clickhouse, ch,
//     duckdb, motherduck, doris, starrocks
//   - Data Lakes & Lakehouses: databricks, deltalake, delta, spark, iceberg,
//     trino, presto, athena, hive, hudi
func DialectFor(name string) (Dialect, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "postgres", "postgresql", "pg", "pgx", "neon", "supabase", "timescaledb", "alloydb", "citus", "aurora":
		return PostgresDialect{}, nil
	case "cockroach", "cockroachdb", "crdb":
		return CockroachDBDialect{}, nil
	case "redshift":
		return RedshiftDialect{}, nil
	case "sqlite", "sqlite3":
		return SQLiteDialect{}, nil
	case "turso", "libsql":
		return TursoDialect{}, nil
	case "d1", "cloudflare-d1", "cloudflare_d1":
		return CloudflareD1Dialect{}, nil
	case "mysql", "planetscale", "vitess", "singlestore":
		return MySQLDialect{}, nil
	case "mariadb":
		return MariaDBDialect{}, nil
	case "tidb":
		return TiDBDialect{}, nil
	case "mssql", "sqlserver", "azuresql", "tsql":
		return MSSQLDialect{}, nil
	case "oracle", "oci", "godror", "ora":
		return OracleDialect{}, nil
	case "snowflake":
		return SnowflakeDialect{}, nil
	case "bigquery", "bq":
		return BigQueryDialect{}, nil
	case "databricks", "deltalake", "delta", "spark", "sparksql":
		return DatabricksDialect{}, nil
	case "iceberg":
		return IcebergDialect{}, nil
	case "trino", "presto", "prestodb":
		return TrinoDialect{}, nil
	case "athena":
		return AthenaDialect{}, nil
	case "clickhouse", "ch":
		return ClickHouseDialect{}, nil
	case "duckdb", "motherduck":
		return DuckDBDialect{}, nil
	case "hive", "hudi":
		return HiveDialect{}, nil
	case "doris", "starrocks":
		return DorisDialect{}, nil
	default:
		return nil, fmt.Errorf("orm: unsupported dialect %q", name)
	}
}

// SupportedDialects returns the canonical list of all built-in ORM dialects.
func SupportedDialects() []string {
	return []string{
		"athena",
		"bigquery",
		"clickhouse",
		"cockroachdb",
		"d1",
		"databricks",
		"doris",
		"duckdb",
		"hive",
		"iceberg",
		"mariadb",
		"mssql",
		"mysql",
		"oracle",
		"postgres",
		"redshift",
		"snowflake",
		"sqlite",
		"tidb",
		"trino",
		"turso",
	}
}

// OpenSQL opens a standard database/sql connection using driverName and dsn and
// wraps it in an *orm.Engine with the automatically selected Dialect.
// Callers register their preferred pure-Go database/sql driver via blank import
// (e.g., _ "github.com/go-sql-driver/mysql", _ "modernc.org/sqlite", etc.).
func OpenSQL(driverName, dsn string, opts ...EngineOption) (*Engine, error) {
	d, err := DialectFor(driverName)
	if err != nil {
		return nil, err
	}
	sqlDB, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("orm: sql.Open(%q): %w", driverName, err)
	}
	return NewSQL(sqlDB, d, opts...), nil
}

/* ───────────────────────── Relational & Distributed SQL Dialects ───────────────────────── */

// CockroachDBDialect targets CockroachDB (Postgres-wire compatible distributed SQL).
type CockroachDBDialect struct{ PostgresDialect }

func (CockroachDBDialect) Name() string { return "cockroachdb" }
func (d CockroachDBDialect) AutoIncrementColumnDef(col *ColumnSchema) string {
	return fmt.Sprintf("%s INT8 DEFAULT unique_rowid() PRIMARY KEY", d.QuoteIdent(col.Column))
}

// MariaDBDialect targets MariaDB 10.5+ (supports INSERT ... RETURNING).
type MariaDBDialect struct{ MySQLDialect }

func (MariaDBDialect) Name() string            { return "mariadb" }
func (MariaDBDialect) SupportsReturning() bool { return true }

// TiDBDialect targets TiDB (MySQL-compatible distributed HTAP database).
type TiDBDialect struct{ MySQLDialect }

func (TiDBDialect) Name() string { return "tidb" }

// TursoDialect targets Turso / libSQL (edge SQLite over HTTP Hrana or libsql driver).
type TursoDialect struct{ SQLiteDialect }

func (TursoDialect) Name() string { return "turso" }

// CloudflareD1Dialect targets Cloudflare D1 (serverless SQLite at the edge).
type CloudflareD1Dialect struct{ SQLiteDialect }

func (CloudflareD1Dialect) Name() string { return "d1" }

// MSSQLDialect targets Microsoft SQL Server and Azure SQL Database.
type MSSQLDialect struct{}

func (MSSQLDialect) Name() string             { return "mssql" }
func (MSSQLDialect) Placeholder(n int) string { return fmt.Sprintf("@p%d", n) }
func (MSSQLDialect) QuoteIdent(ident string) string {
	return "[" + strings.ReplaceAll(ident, "]", "]]") + "]"
}
func (MSSQLDialect) SupportsReturning() bool { return false }

func (d MSSQLDialect) AutoIncrementColumnDef(col *ColumnSchema) string {
	sqlType := "BIGINT"
	if col.SQLType != "" {
		sqlType = col.SQLType
	}
	return fmt.Sprintf("%s %s IDENTITY(1,1) PRIMARY KEY", d.QuoteIdent(col.Column), sqlType)
}

func (MSSQLDialect) ColumnType(col *ColumnSchema) string {
	if col.SQLType != "" {
		return col.SQLType
	}
	if col.IsJSON || col.IsVector {
		return "NVARCHAR(MAX)"
	}
	t := derefReflectType(col.GoType)
	if t.PkgPath() == "time" && t.Name() == "Time" {
		return "DATETIMEOFFSET"
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return "VARBINARY(MAX)"
	}
	switch t.Kind() {
	case reflect.Bool:
		return "BIT"
	case reflect.Int8, reflect.Int16, reflect.Uint8, reflect.Uint16:
		return "SMALLINT"
	case reflect.Int32, reflect.Uint32:
		return "INT"
	case reflect.Int, reflect.Int64, reflect.Uint, reflect.Uint64:
		return "BIGINT"
	case reflect.Float32:
		return "REAL"
	case reflect.Float64:
		return "FLOAT"
	case reflect.String:
		return "NVARCHAR(MAX)"
	default:
		return "NVARCHAR(MAX)"
	}
}

func (MSSQLDialect) UpsertClause(_, _ []string) string { return "" }

func (d MSSQLDialect) RenderPagination(limit, offset int, hasLimit, hasOffset bool, argIdx int) (string, []any, int) {
	var args []any
	var b strings.Builder
	off := offset
	if !hasOffset {
		off = 0
	}
	argIdx++
	b.WriteString(" OFFSET ")
	b.WriteString(d.Placeholder(argIdx))
	b.WriteString(" ROWS")
	args = append(args, off)
	if hasLimit {
		argIdx++
		b.WriteString(" FETCH NEXT ")
		b.WriteString(d.Placeholder(argIdx))
		b.WriteString(" ROWS ONLY")
		args = append(args, limit)
	}
	return b.String(), args, argIdx
}

// OracleDialect targets Oracle Database 12c+ / Autonomous Database.
type OracleDialect struct{}

func (OracleDialect) Name() string             { return "oracle" }
func (OracleDialect) Placeholder(n int) string { return fmt.Sprintf(":%d", n) }
func (OracleDialect) QuoteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}
func (OracleDialect) SupportsReturning() bool { return false }

func (d OracleDialect) AutoIncrementColumnDef(col *ColumnSchema) string {
	sqlType := "NUMBER(19)"
	if col.SQLType != "" {
		sqlType = col.SQLType
	}
	return fmt.Sprintf("%s %s GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY", d.QuoteIdent(col.Column), sqlType)
}

func (OracleDialect) ColumnType(col *ColumnSchema) string {
	if col.SQLType != "" {
		return col.SQLType
	}
	if col.IsJSON {
		return "CLOB"
	}
	if col.IsVector {
		if col.VectorDims > 0 {
			return fmt.Sprintf("VECTOR(%d, FLOAT32)", col.VectorDims)
		}
		return "VECTOR"
	}
	t := derefReflectType(col.GoType)
	if t.PkgPath() == "time" && t.Name() == "Time" {
		return "TIMESTAMP WITH TIME ZONE"
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return "BLOB"
	}
	switch t.Kind() {
	case reflect.Bool:
		return "NUMBER(1)"
	case reflect.Int8, reflect.Int16, reflect.Uint8, reflect.Uint16:
		return "NUMBER(5)"
	case reflect.Int32, reflect.Uint32:
		return "NUMBER(10)"
	case reflect.Int, reflect.Int64, reflect.Uint, reflect.Uint64:
		return "NUMBER(19)"
	case reflect.Float32:
		return "BINARY_FLOAT"
	case reflect.Float64:
		return "BINARY_DOUBLE"
	case reflect.String:
		return "VARCHAR2(4000)"
	default:
		return "CLOB"
	}
}

func (OracleDialect) UpsertClause(_, _ []string) string { return "" }

func (d OracleDialect) RenderPagination(limit, offset int, hasLimit, hasOffset bool, argIdx int) (string, []any, int) {
	var args []any
	var b strings.Builder
	if hasOffset {
		argIdx++
		b.WriteString(" OFFSET ")
		b.WriteString(d.Placeholder(argIdx))
		b.WriteString(" ROWS")
		args = append(args, offset)
	}
	if hasLimit {
		argIdx++
		b.WriteString(" FETCH NEXT ")
		b.WriteString(d.Placeholder(argIdx))
		b.WriteString(" ROWS ONLY")
		args = append(args, limit)
	}
	return b.String(), args, argIdx
}

/* ───────────────────────── Cloud Data Warehouses & Analytical OLAP ───────────────────────── */

// SnowflakeDialect targets Snowflake Cloud Data Platform.
type SnowflakeDialect struct{}

func (SnowflakeDialect) Name() string             { return "snowflake" }
func (SnowflakeDialect) Placeholder(_ int) string { return "?" }
func (SnowflakeDialect) QuoteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}
func (SnowflakeDialect) SupportsReturning() bool { return false }

func (d SnowflakeDialect) AutoIncrementColumnDef(col *ColumnSchema) string {
	return fmt.Sprintf("%s BIGINT AUTOINCREMENT PRIMARY KEY", d.QuoteIdent(col.Column))
}

func (SnowflakeDialect) ColumnType(col *ColumnSchema) string {
	if col.SQLType != "" {
		return col.SQLType
	}
	if col.IsVector {
		if col.VectorDims > 0 {
			return fmt.Sprintf("VECTOR(FLOAT, %d)", col.VectorDims)
		}
		return "ARRAY"
	}
	if col.IsJSON {
		return "VARIANT"
	}
	t := derefReflectType(col.GoType)
	if t.PkgPath() == "time" && t.Name() == "Time" {
		return "TIMESTAMP_TZ"
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return "BINARY"
	}
	switch t.Kind() {
	case reflect.Bool:
		return "BOOLEAN"
	case reflect.Int8, reflect.Int16, reflect.Uint8, reflect.Uint16:
		return "SMALLINT"
	case reflect.Int32, reflect.Uint32:
		return "INTEGER"
	case reflect.Int, reflect.Int64, reflect.Uint, reflect.Uint64:
		return "BIGINT"
	case reflect.Float32, reflect.Float64:
		return "FLOAT"
	case reflect.String:
		return "VARCHAR"
	default:
		return "VARIANT"
	}
}

func (SnowflakeDialect) UpsertClause(_, _ []string) string { return "" }

func (SnowflakeDialect) TimeTravelVersionClause(version string) string {
	return fmt.Sprintf("AT(STATEMENT => '%s')", escapeSQLLiteral(version))
}

func (SnowflakeDialect) TimeTravelTimestampClause(ts time.Time) string {
	return fmt.Sprintf("AT(TIMESTAMP => '%s'::TIMESTAMP_TZ)", ts.UTC().Format(time.RFC3339Nano))
}

func (d SnowflakeDialect) TableSuffix(opts LakeTableOptions) string {
	if len(opts.ClusterBy) > 0 {
		return " CLUSTER BY (" + joinQuoted(d, opts.ClusterBy) + ")"
	}
	return ""
}

// BigQueryDialect targets Google Cloud BigQuery.
type BigQueryDialect struct{}

func (BigQueryDialect) Name() string             { return "bigquery" }
func (BigQueryDialect) Placeholder(_ int) string { return "?" }
func (BigQueryDialect) QuoteIdent(ident string) string {
	return "`" + strings.ReplaceAll(ident, "`", "\\`") + "`"
}
func (BigQueryDialect) SupportsReturning() bool { return false }

func (d BigQueryDialect) AutoIncrementColumnDef(col *ColumnSchema) string {
	return fmt.Sprintf("%s INT64", d.QuoteIdent(col.Column))
}

func (BigQueryDialect) ColumnType(col *ColumnSchema) string {
	if col.SQLType != "" {
		return col.SQLType
	}
	if col.IsVector {
		return "ARRAY<FLOAT64>"
	}
	if col.IsJSON {
		return "JSON"
	}
	t := derefReflectType(col.GoType)
	if t.PkgPath() == "time" && t.Name() == "Time" {
		return "TIMESTAMP"
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return "BYTES"
	}
	switch t.Kind() {
	case reflect.Bool:
		return "BOOL"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "INT64"
	case reflect.Float32, reflect.Float64:
		return "FLOAT64"
	case reflect.String:
		return "STRING"
	default:
		return "JSON"
	}
}

func (BigQueryDialect) UpsertClause(_, _ []string) string { return "" }

func (BigQueryDialect) TimeTravelVersionClause(_ string) string { return "" }

func (BigQueryDialect) TimeTravelTimestampClause(ts time.Time) string {
	return fmt.Sprintf("FOR SYSTEM_TIME AS OF TIMESTAMP '%s'", ts.UTC().Format(time.RFC3339Nano))
}

func (d BigQueryDialect) TableSuffix(opts LakeTableOptions) string {
	var b strings.Builder
	if len(opts.PartitionBy) > 0 {
		b.WriteString(" PARTITION BY ")
		b.WriteString(strings.Join(opts.PartitionBy, ", "))
	}
	if len(opts.ClusterBy) > 0 {
		b.WriteString(" CLUSTER BY ")
		b.WriteString(joinQuoted(d, opts.ClusterBy))
	}
	if len(opts.Properties) > 0 {
		b.WriteString(" OPTIONS(")
		b.WriteString(formatKVProps(opts.Properties, "="))
		b.WriteByte(')')
	}
	return b.String()
}

// RedshiftDialect targets Amazon Redshift.
type RedshiftDialect struct{ PostgresDialect }

func (RedshiftDialect) Name() string            { return "redshift" }
func (RedshiftDialect) SupportsReturning() bool { return false }

func (d RedshiftDialect) AutoIncrementColumnDef(col *ColumnSchema) string {
	return fmt.Sprintf("%s BIGINT IDENTITY(1,1) PRIMARY KEY", d.QuoteIdent(col.Column))
}

func (RedshiftDialect) ColumnType(col *ColumnSchema) string {
	if col.SQLType != "" {
		return col.SQLType
	}
	if col.IsJSON || col.IsVector {
		return "SUPER"
	}
	t := derefReflectType(col.GoType)
	if t.Kind() == reflect.String {
		return "VARCHAR(65535)"
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return "VARBYTE"
	}
	return PostgresDialect{}.ColumnType(col)
}

func (d RedshiftDialect) TableSuffix(opts LakeTableOptions) string {
	var b strings.Builder
	if opts.DistKey != "" {
		b.WriteString(" DISTKEY(")
		b.WriteString(d.QuoteIdent(opts.DistKey))
		b.WriteByte(')')
	}
	if len(opts.OrderBy) > 0 {
		b.WriteString(" SORTKEY(")
		b.WriteString(joinQuoted(d, opts.OrderBy))
		b.WriteByte(')')
	}
	return b.String()
}

// ClickHouseDialect targets ClickHouse real-time analytical OLAP databases.
type ClickHouseDialect struct{}

func (ClickHouseDialect) Name() string             { return "clickhouse" }
func (ClickHouseDialect) Placeholder(_ int) string { return "?" }
func (ClickHouseDialect) QuoteIdent(ident string) string {
	return "`" + strings.ReplaceAll(ident, "`", "``") + "`"
}
func (ClickHouseDialect) SupportsReturning() bool { return false }

func (d ClickHouseDialect) AutoIncrementColumnDef(col *ColumnSchema) string {
	return fmt.Sprintf("%s UInt64", d.QuoteIdent(col.Column))
}

func (ClickHouseDialect) ColumnType(col *ColumnSchema) string {
	if col.SQLType != "" {
		return col.SQLType
	}
	if col.IsVector {
		return "Array(Float32)"
	}
	if col.IsJSON {
		return "JSON"
	}
	t := derefReflectType(col.GoType)
	if t.PkgPath() == "time" && t.Name() == "Time" {
		return "DateTime64(6, 'UTC')"
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return "String"
	}
	switch t.Kind() {
	case reflect.Bool:
		return "Bool"
	case reflect.Int8:
		return "Int8"
	case reflect.Int16:
		return "Int16"
	case reflect.Int32:
		return "Int32"
	case reflect.Int, reflect.Int64:
		return "Int64"
	case reflect.Uint8:
		return "UInt8"
	case reflect.Uint16:
		return "UInt16"
	case reflect.Uint32:
		return "UInt32"
	case reflect.Uint, reflect.Uint64:
		return "UInt64"
	case reflect.Float32:
		return "Float32"
	case reflect.Float64:
		return "Float64"
	case reflect.String:
		return "String"
	default:
		return "JSON"
	}
}

func (ClickHouseDialect) UpsertClause(_, _ []string) string { return "" }

func (d ClickHouseDialect) TableSuffix(opts LakeTableOptions) string {
	var b strings.Builder
	engine := opts.Engine
	if engine == "" {
		engine = "MergeTree()"
	}
	b.WriteString(" ENGINE = ")
	b.WriteString(engine)
	if len(opts.PartitionBy) > 0 {
		b.WriteString(" PARTITION BY ")
		b.WriteString(strings.Join(opts.PartitionBy, ", "))
	}
	if len(opts.OrderBy) > 0 {
		b.WriteString(" ORDER BY (")
		b.WriteString(joinQuoted(d, opts.OrderBy))
		b.WriteByte(')')
	} else {
		b.WriteString(" ORDER BY tuple()")
	}
	return b.String()
}

func (ClickHouseDialect) ExternalTableExpr(format, uri string) string {
	chFmt := "Parquet"
	switch strings.ToLower(format) {
	case "csv":
		chFmt = "CSVWithNames"
	case "json", "ndjson", "jsonl":
		chFmt = "JSONEachRow"
	case "orc":
		chFmt = "ORC"
	case "avro":
		chFmt = "Avro"
	}
	if strings.HasPrefix(uri, "http://") || strings.HasPrefix(uri, "https://") || strings.HasPrefix(uri, "s3://") {
		return fmt.Sprintf("s3('%s', '%s')", escapeSQLLiteral(uri), chFmt)
	}
	return fmt.Sprintf("file('%s', '%s')", escapeSQLLiteral(uri), chFmt)
}

// DuckDBDialect targets DuckDB and MotherDuck (in-process & cloud analytical lakehouse).
type DuckDBDialect struct{}

func (DuckDBDialect) Name() string             { return "duckdb" }
func (DuckDBDialect) Placeholder(n int) string { return fmt.Sprintf("$%d", n) }
func (DuckDBDialect) QuoteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}
func (DuckDBDialect) SupportsReturning() bool { return true }

func (d DuckDBDialect) AutoIncrementColumnDef(col *ColumnSchema) string {
	return fmt.Sprintf("%s BIGINT PRIMARY KEY", d.QuoteIdent(col.Column))
}

func (DuckDBDialect) ColumnType(col *ColumnSchema) string {
	if col.SQLType != "" {
		return col.SQLType
	}
	if col.IsVector {
		if col.VectorDims > 0 {
			return fmt.Sprintf("FLOAT[%d]", col.VectorDims)
		}
		return "FLOAT[]"
	}
	if col.IsJSON {
		return "JSON"
	}
	t := derefReflectType(col.GoType)
	if t.PkgPath() == "time" && t.Name() == "Time" {
		return "TIMESTAMPTZ"
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return "BLOB"
	}
	switch t.Kind() {
	case reflect.Bool:
		return "BOOLEAN"
	case reflect.Int8, reflect.Int16, reflect.Uint8, reflect.Uint16:
		return "SMALLINT"
	case reflect.Int32, reflect.Uint32:
		return "INTEGER"
	case reflect.Int, reflect.Int64:
		return "BIGINT"
	case reflect.Uint, reflect.Uint64:
		return "UBIGINT"
	case reflect.Float32:
		return "FLOAT"
	case reflect.Float64:
		return "DOUBLE"
	case reflect.String:
		return "VARCHAR"
	default:
		return "JSON"
	}
}

func (d DuckDBDialect) UpsertClause(conflictCols, updateCols []string) string {
	return PostgresDialect{}.UpsertClause(conflictCols, updateCols)
}

func (DuckDBDialect) ExternalTableExpr(format, uri string) string {
	u := escapeSQLLiteral(uri)
	switch strings.ToLower(format) {
	case "parquet":
		return fmt.Sprintf("read_parquet('%s')", u)
	case "csv":
		return fmt.Sprintf("read_csv_auto('%s')", u)
	case "json", "ndjson", "jsonl":
		return fmt.Sprintf("read_json_auto('%s')", u)
	case "iceberg":
		return fmt.Sprintf("iceberg_scan('%s')", u)
	case "delta", "deltalake":
		return fmt.Sprintf("delta_scan('%s')", u)
	default:
		return fmt.Sprintf("read_parquet('%s')", u)
	}
}

// DorisDialect targets Apache Doris and StarRocks (MySQL-wire MPP analytical OLAP).
type DorisDialect struct{ MySQLDialect }

func (DorisDialect) Name() string { return "doris" }

func (d DorisDialect) TableSuffix(opts LakeTableOptions) string {
	var b strings.Builder
	if len(opts.OrderBy) > 0 {
		b.WriteString(" DUPLICATE KEY(")
		b.WriteString(joinQuoted(d, opts.OrderBy))
		b.WriteByte(')')
	}
	if opts.DistKey != "" {
		buckets := opts.Buckets
		if buckets <= 0 {
			buckets = 16
		}
		b.WriteString(fmt.Sprintf(" DISTRIBUTED BY HASH(%s) BUCKETS %d", d.QuoteIdent(opts.DistKey), buckets))
	}
	return b.String()
}

/* ───────────────────────── Open Data Lakehouses & Federated Query Engines ───────────────────────── */

// DatabricksDialect targets Databricks SQL, Delta Lake, and Apache Spark SQL.
type DatabricksDialect struct{}

func (DatabricksDialect) Name() string             { return "databricks" }
func (DatabricksDialect) Placeholder(_ int) string { return "?" }
func (DatabricksDialect) QuoteIdent(ident string) string {
	return "`" + strings.ReplaceAll(ident, "`", "``") + "`"
}
func (DatabricksDialect) SupportsReturning() bool { return false }

func (d DatabricksDialect) AutoIncrementColumnDef(col *ColumnSchema) string {
	return fmt.Sprintf("%s BIGINT GENERATED ALWAYS AS IDENTITY", d.QuoteIdent(col.Column))
}

func (DatabricksDialect) ColumnType(col *ColumnSchema) string {
	if col.SQLType != "" {
		return col.SQLType
	}
	if col.IsVector {
		return "ARRAY<FLOAT>"
	}
	if col.IsJSON {
		return "VARIANT"
	}
	t := derefReflectType(col.GoType)
	if t.PkgPath() == "time" && t.Name() == "Time" {
		return "TIMESTAMP"
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return "BINARY"
	}
	switch t.Kind() {
	case reflect.Bool:
		return "BOOLEAN"
	case reflect.Int8:
		return "TINYINT"
	case reflect.Int16:
		return "SMALLINT"
	case reflect.Int32, reflect.Uint32:
		return "INT"
	case reflect.Int, reflect.Int64, reflect.Uint, reflect.Uint64:
		return "BIGINT"
	case reflect.Float32:
		return "FLOAT"
	case reflect.Float64:
		return "DOUBLE"
	case reflect.String:
		return "STRING"
	default:
		return "VARIANT"
	}
}

func (DatabricksDialect) UpsertClause(_, _ []string) string { return "" }

func (DatabricksDialect) TimeTravelVersionClause(version string) string {
	return fmt.Sprintf("VERSION AS OF %s", escapeSQLLiteral(version))
}

func (DatabricksDialect) TimeTravelTimestampClause(ts time.Time) string {
	return fmt.Sprintf("TIMESTAMP AS OF '%s'", ts.UTC().Format(time.RFC3339Nano))
}

func (d DatabricksDialect) TableSuffix(opts LakeTableOptions) string {
	var b strings.Builder
	format := opts.Format
	if format == "" {
		format = "DELTA"
	}
	b.WriteString(" USING ")
	b.WriteString(strings.ToUpper(format))
	if len(opts.PartitionBy) > 0 {
		b.WriteString(" PARTITIONED BY (")
		b.WriteString(strings.Join(opts.PartitionBy, ", "))
		b.WriteByte(')')
	}
	if len(opts.ClusterBy) > 0 {
		b.WriteString(" CLUSTER BY (")
		b.WriteString(joinQuoted(d, opts.ClusterBy))
		b.WriteByte(')')
	}
	if opts.Location != "" {
		b.WriteString(fmt.Sprintf(" LOCATION '%s'", escapeSQLLiteral(opts.Location)))
	}
	if len(opts.Properties) > 0 {
		b.WriteString(" TBLPROPERTIES (")
		b.WriteString(formatKVProps(opts.Properties, "="))
		b.WriteByte(')')
	}
	return b.String()
}

func (DatabricksDialect) ExternalTableExpr(format, uri string) string {
	f := strings.ToLower(format)
	if f == "" {
		f = "parquet"
	}
	return fmt.Sprintf("%s.`%s`", f, strings.ReplaceAll(uri, "`", ""))
}

// IcebergDialect targets Apache Iceberg open table format catalogs (Spark/Trino/Dremio/Snowflake).
type IcebergDialect struct{}

func (IcebergDialect) Name() string             { return "iceberg" }
func (IcebergDialect) Placeholder(_ int) string { return "?" }
func (IcebergDialect) QuoteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}
func (IcebergDialect) SupportsReturning() bool { return false }

func (d IcebergDialect) AutoIncrementColumnDef(col *ColumnSchema) string {
	return fmt.Sprintf("%s BIGINT", d.QuoteIdent(col.Column))
}

func (IcebergDialect) ColumnType(col *ColumnSchema) string {
	if col.SQLType != "" {
		return col.SQLType
	}
	if col.IsVector {
		return "ARRAY<FLOAT>"
	}
	if col.IsJSON {
		return "STRING"
	}
	t := derefReflectType(col.GoType)
	if t.PkgPath() == "time" && t.Name() == "Time" {
		return "TIMESTAMPTZ"
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return "BINARY"
	}
	switch t.Kind() {
	case reflect.Bool:
		return "BOOLEAN"
	case reflect.Int8, reflect.Int16, reflect.Int32, reflect.Uint8, reflect.Uint16, reflect.Uint32:
		return "INT"
	case reflect.Int, reflect.Int64, reflect.Uint, reflect.Uint64:
		return "BIGINT"
	case reflect.Float32:
		return "FLOAT"
	case reflect.Float64:
		return "DOUBLE"
	case reflect.String:
		return "STRING"
	default:
		return "STRING"
	}
}

func (IcebergDialect) UpsertClause(_, _ []string) string { return "" }

func (IcebergDialect) TimeTravelVersionClause(version string) string {
	return fmt.Sprintf("FOR VERSION AS OF %s", escapeSQLLiteral(version))
}

func (IcebergDialect) TimeTravelTimestampClause(ts time.Time) string {
	return fmt.Sprintf("FOR TIMESTAMP AS OF TIMESTAMP '%s'", ts.UTC().Format(time.RFC3339Nano))
}

func (IcebergDialect) TableSuffix(opts LakeTableOptions) string {
	var b strings.Builder
	b.WriteString(" USING iceberg")
	if len(opts.PartitionBy) > 0 {
		b.WriteString(" PARTITIONED BY (")
		b.WriteString(strings.Join(opts.PartitionBy, ", "))
		b.WriteByte(')')
	}
	if opts.Location != "" {
		b.WriteString(fmt.Sprintf(" LOCATION '%s'", escapeSQLLiteral(opts.Location)))
	}
	props := make(map[string]string, len(opts.Properties)+1)
	props["format-version"] = "2"
	for k, v := range opts.Properties {
		props[k] = v
	}
	b.WriteString(" TBLPROPERTIES (")
	b.WriteString(formatKVProps(props, "="))
	b.WriteByte(')')
	return b.String()
}

// TrinoDialect targets Trino and Presto federated SQL query engines.
type TrinoDialect struct{}

func (TrinoDialect) Name() string             { return "trino" }
func (TrinoDialect) Placeholder(_ int) string { return "?" }
func (TrinoDialect) QuoteIdent(ident string) string {
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`
}
func (TrinoDialect) SupportsReturning() bool { return false }

func (d TrinoDialect) AutoIncrementColumnDef(col *ColumnSchema) string {
	return fmt.Sprintf("%s BIGINT", d.QuoteIdent(col.Column))
}

func (TrinoDialect) ColumnType(col *ColumnSchema) string {
	if col.SQLType != "" {
		return col.SQLType
	}
	if col.IsVector {
		return "ARRAY(REAL)"
	}
	if col.IsJSON {
		return "JSON"
	}
	t := derefReflectType(col.GoType)
	if t.PkgPath() == "time" && t.Name() == "Time" {
		return "TIMESTAMP(6) WITH TIME ZONE"
	}
	if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
		return "VARBINARY"
	}
	switch t.Kind() {
	case reflect.Bool:
		return "BOOLEAN"
	case reflect.Int8:
		return "TINYINT"
	case reflect.Int16:
		return "SMALLINT"
	case reflect.Int32, reflect.Uint32:
		return "INTEGER"
	case reflect.Int, reflect.Int64, reflect.Uint, reflect.Uint64:
		return "BIGINT"
	case reflect.Float32:
		return "REAL"
	case reflect.Float64:
		return "DOUBLE"
	case reflect.String:
		return "VARCHAR"
	default:
		return "JSON"
	}
}

func (TrinoDialect) UpsertClause(_, _ []string) string { return "" }

func (TrinoDialect) TimeTravelVersionClause(version string) string {
	return fmt.Sprintf("FOR VERSION AS OF %s", escapeSQLLiteral(version))
}

func (TrinoDialect) TimeTravelTimestampClause(ts time.Time) string {
	return fmt.Sprintf("FOR TIMESTAMP AS OF TIMESTAMP '%s UTC'", ts.UTC().Format("2006-01-02 15:04:05.000"))
}

func (TrinoDialect) TableSuffix(opts LakeTableOptions) string {
	var parts []string
	if opts.Format != "" {
		parts = append(parts, fmt.Sprintf("format = '%s'", escapeSQLLiteral(strings.ToUpper(opts.Format))))
	}
	if opts.Location != "" {
		parts = append(parts, fmt.Sprintf("external_location = '%s'", escapeSQLLiteral(opts.Location)))
	}
	if len(opts.PartitionBy) > 0 {
		quoted := make([]string, len(opts.PartitionBy))
		for i, p := range opts.PartitionBy {
			quoted[i] = "'" + escapeSQLLiteral(p) + "'"
		}
		parts = append(parts, fmt.Sprintf("partitioned_by = ARRAY[%s]", strings.Join(quoted, ", ")))
	}
	for _, k := range sortedKeys(opts.Properties) {
		parts = append(parts, fmt.Sprintf("%s = '%s'", k, escapeSQLLiteral(opts.Properties[k])))
	}
	if len(parts) == 0 {
		return ""
	}
	return " WITH (" + strings.Join(parts, ", ") + ")"
}

// AthenaDialect targets Amazon Athena (Trino/Presto engine over S3 Parquet/Iceberg/Delta).
type AthenaDialect struct{ TrinoDialect }

func (AthenaDialect) Name() string { return "athena" }

// HiveDialect targets Apache Hive and Apache Hudi data lake tables.
type HiveDialect struct{ DatabricksDialect }

func (HiveDialect) Name() string { return "hive" }

func (HiveDialect) TableSuffix(opts LakeTableOptions) string {
	var b strings.Builder
	if len(opts.PartitionBy) > 0 {
		b.WriteString(" PARTITIONED BY (")
		b.WriteString(strings.Join(opts.PartitionBy, ", "))
		b.WriteByte(')')
	}
	format := strings.ToUpper(opts.Format)
	if format == "HUDI" {
		b.WriteString(" USING hudi")
	} else {
		if format == "" {
			format = "PARQUET"
		}
		b.WriteString(" STORED AS ")
		b.WriteString(format)
	}
	if opts.Location != "" {
		b.WriteString(fmt.Sprintf(" LOCATION '%s'", escapeSQLLiteral(opts.Location)))
	}
	if len(opts.Properties) > 0 {
		b.WriteString(" TBLPROPERTIES (")
		b.WriteString(formatKVProps(opts.Properties, "="))
		b.WriteByte(')')
	}
	return b.String()
}

/* ───────────────────────── Shared SQL Formatting Helpers ───────────────────────── */

func escapeSQLLiteral(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}

func joinQuoted(d Dialect, cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		out[i] = d.QuoteIdent(c)
	}
	return strings.Join(out, ", ")
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func formatKVProps(m map[string]string, sep string) string {
	keys := sortedKeys(m)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("'%s' %s '%s'", escapeSQLLiteral(k), sep, escapeSQLLiteral(m[k])))
	}
	return strings.Join(parts, ", ")
}
