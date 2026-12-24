package orm

import (
	"fmt"
	"strings"
	"time"
)

// AsOfVersion configures a data lakehouse time-travel query at a specific
// snapshot ID or table version (supported by Iceberg, Delta Lake, Databricks,
// Trino, Athena, and Snowflake dialects).
func (q *QueryBuilder[T]) AsOfVersion(version string) *QueryBuilder[T] {
	q.asOfVersion = version
	q.asOfTime = time.Time{}
	return q
}

// AsOfTimestamp configures a point-in-time query at timestamp ts (supported by
// Iceberg, Delta Lake, Databricks, Snowflake, BigQuery, Trino, and Athena).
func (q *QueryBuilder[T]) AsOfTimestamp(ts time.Time) *QueryBuilder[T] {
	q.asOfTime = ts.UTC()
	q.asOfVersion = ""
	return q
}

// FromSource overrides the FROM clause with a raw external data lake expression
// (such as DuckDB `read_parquet('s3://...')` or Databricks `parquet.`...``).
func (q *QueryBuilder[T]) FromSource(rawExpr string) *QueryBuilder[T] {
	q.fromRaw = rawExpr
	return q
}

// FromExternal starts a typed query against an external data lake file or table
// format ("parquet", "csv", "json", "iceberg", "delta") using the engine's
// dialect-native table scan expression.
func FromExternal[T any](engine *Engine, format, uri string) *QueryBuilder[T] {
	q := Query[T](engine)
	if ext, ok := engine.dialect.(ExternalScanDialect); ok {
		q.fromRaw = ext.ExternalTableExpr(format, uri)
	} else {
		q.fromRaw = fmt.Sprintf("read_%s('%s')", strings.ToLower(format), escapeSQLLiteral(uri))
	}
	return q
}

// FromParquet queries Parquet file(s) on S3/GCS/local disk with full typed scanning.
func FromParquet[T any](engine *Engine, uri string) *QueryBuilder[T] {
	return FromExternal[T](engine, "parquet", uri)
}

// FromCSV queries CSV file(s) with full typed scanning.
func FromCSV[T any](engine *Engine, uri string) *QueryBuilder[T] {
	return FromExternal[T](engine, "csv", uri)
}

// FromJSON queries JSON / NDJSON file(s) with full typed scanning.
func FromJSON[T any](engine *Engine, uri string) *QueryBuilder[T] {
	return FromExternal[T](engine, "json", uri)
}

// FromDelta queries a Delta Lake table URI directly.
func FromDelta[T any](engine *Engine, uri string) *QueryBuilder[T] {
	return FromExternal[T](engine, "delta", uri)
}

// FromIceberg queries an Apache Iceberg table URI directly.
func FromIceberg[T any](engine *Engine, uri string) *QueryBuilder[T] {
	return FromExternal[T](engine, "iceberg", uri)
}

// GenerateLakeDDL produces dialect-aware CREATE TABLE DDL including data lake
// and warehouse physical layout suffixes (USING DELTA / USING iceberg / ENGINE =
// MergeTree() / PARTITIONED BY / CLUSTER BY / LOCATION / TBLPROPERTIES / DISTKEY).
func (e *Engine) GenerateLakeDDL(model any, opts LakeTableOptions) (string, error) {
	stmts, err := e.GenerateDDL(model)
	if err != nil {
		return "", err
	}
	if len(stmts) == 0 {
		return "", fmt.Errorf("orm: no DDL generated for %T", model)
	}
	createSQL := stmts[0]
	if td, ok := e.dialect.(TableDDLDialect); ok {
		if suffix := td.TableSuffix(opts); suffix != "" {
			createSQL += suffix
		}
	}
	return createSQL, nil
}
