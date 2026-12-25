export const dialects = {
  postgres: 'PostgreSQL', sqlite: 'SQLite', mysql: 'MySQL', mariadb: 'MariaDB',
  mssql: 'SQL Server', oracle: 'Oracle', cockroachdb: 'CockroachDB', tidb: 'TiDB',
  turso: 'Turso', d1: 'Cloudflare D1',
  snowflake: 'Snowflake', bigquery: 'BigQuery', redshift: 'Redshift',
  clickhouse: 'ClickHouse', duckdb: 'DuckDB', doris: 'Apache Doris',
  databricks: 'Databricks', iceberg: 'Apache Iceberg', trino: 'Trino',
  athena: 'Amazon Athena', hive: 'Apache Hive',
}
export type Dialect = keyof typeof dialects
export const modes = {
  table: 'Current table',
  timestamp: 'At a timestamp',
  version: 'At a version',
  parquet: 'Parquet files',
}
export type Mode = keyof typeof modes

export function queryModes(dialect: Dialect): Mode[] {
  const options: Mode[] = ['table']
  if (['iceberg', 'trino', 'athena', 'databricks', 'hive', 'snowflake'].includes(dialect)) {
    options.push('timestamp', 'version')
  } else if (dialect === 'bigquery') {
    options.push('timestamp')
  }
  if (['duckdb', 'clickhouse', 'databricks', 'hive'].includes(dialect)) options.push('parquet')
  return options
}

export function ormProgram(dialect: Dialect, mode: Mode, limit: number) {
  const version = dialect === 'snowflake' ? '01b3cf09-0001-1a02-0000-123456789abc' : '42'
  const source = {
    table: 'orm.Query[Event](eng)',
    version: `orm.Query[Event](eng).AsOfVersion("${version}")`,
    timestamp: 'orm.Query[Event](eng).AsOfTimestamp(\n\t\ttime.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),\n\t)',
    parquet: 'orm.FromParquet[Event](eng, "s3://forest-lake/events/*.parquet")',
  }[mode]
  return `package main

import (
	"context"
	"fmt"
	"time"

	"github.com/nuulabhq/goforest/orm"
)

func main() {
	dialect, err := orm.DialectFor("${dialect}")
	if err != nil {
		panic(err)
	}
	eng := orm.New(nil, dialect) // Build SQL offline.
	q := ${source}.
		Select("id", "tenant_id", "amount", "created_at").
		Filter(
			orm.Column[string]("tenant_id").Eq("acme"),
			orm.Column[float64]("amount").Gte(100),
		).
		OrderBy("created_at", orm.Desc).
		Limit(${limit})

	sql, args := q.ToSQL()
	fmt.Println(sql)
	fmt.Println(args)

	ddl, err := eng.GenerateLakeDDL(Event{}, orm.LakeTableOptions{})
	if err != nil {
		panic(err)
	}
	fmt.Println(ddl)
}

type Event struct {
	ID        int64
	TenantID  string
	Amount    float64
	CreatedAt time.Time
}

// Only call this with a query built on a connected engine.
func stream(ctx context.Context, q *orm.QueryBuilder[Event]) error {
	for event, err := range q.Stream(ctx) {
		if err != nil {
			return err
		}
		fmt.Println(event)
	}
	return nil
}
`
}

export function boundArgs(args: string, limit: number) {
  return args.replace('{{limit}}', String(limit))
}
