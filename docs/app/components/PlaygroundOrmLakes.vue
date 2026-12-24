<script setup lang="ts">
import { Database, Clock, Layers, Copy, Check } from 'lucide-vue-next'

interface DialectSpec {
  id: string
  name: string
  category: 'OLTP' | 'Warehouse' | 'Lakehouse' | 'Analytical'
  quote: [string, string]
  placeholder: (n: number) => string
  timeTravelVersion?: (v: string) => string
  timeTravelTs?: (ts: string) => string
  externalScan?: (uri: string) => string
  upsert: string
  ddlType: { id: string; json: string; ts: string; extra?: string }
  goConstructor: string
}

const DIALECTS: DialectSpec[] = [
  { id: 'postgres', name: 'PostgreSQL', category: 'OLTP', quote: ['"', '"'], placeholder: (n) => `$${n}`, upsert: 'ON CONFLICT ("id") DO UPDATE SET "amount" = EXCLUDED."amount"', ddlType: { id: 'UUID PRIMARY KEY', json: 'JSONB', ts: 'TIMESTAMPTZ' }, goConstructor: 'orm.PostgresDialect()' },
  { id: 'mysql', name: 'MySQL', category: 'OLTP', quote: ['`', '`'], placeholder: () => '?', upsert: 'ON DUPLICATE KEY UPDATE `amount` = VALUES(`amount`)', ddlType: { id: 'CHAR(36) PRIMARY KEY', json: 'JSON', ts: 'DATETIME(6)' }, goConstructor: 'orm.MySQLDialect()' },
  { id: 'mariadb', name: 'MariaDB', category: 'OLTP', quote: ['`', '`'], placeholder: () => '?', upsert: 'ON DUPLICATE KEY UPDATE `amount` = VALUES(`amount`)', ddlType: { id: 'UUID PRIMARY KEY', json: 'LONGTEXT CHECK (JSON_VALID(meta))', ts: 'DATETIME(6)' }, goConstructor: 'orm.MariaDBDialect()' },
  { id: 'sqlite', name: 'SQLite / LibSQL', category: 'OLTP', quote: ['"', '"'], placeholder: () => '?', upsert: 'ON CONFLICT("id") DO UPDATE SET "amount" = excluded."amount"', ddlType: { id: 'TEXT PRIMARY KEY', json: 'TEXT', ts: 'TEXT' }, goConstructor: 'orm.SQLiteDialect()' },
  { id: 'cockroach', name: 'CockroachDB', category: 'OLTP', quote: ['"', '"'], placeholder: (n) => `$${n}`, timeTravelTs: (ts) => `AS OF SYSTEM TIME '${ts}'`, upsert: 'ON CONFLICT ("id") DO UPDATE SET "amount" = EXCLUDED."amount"', ddlType: { id: 'UUID PRIMARY KEY', json: 'JSONB', ts: 'TIMESTAMPTZ' }, goConstructor: 'orm.CockroachDBDialect()' },
  { id: 'mssql', name: 'SQL Server', category: 'OLTP', quote: ['[', ']'], placeholder: (n) => `@p${n}`, upsert: 'MERGE INTO [events] ... WHEN MATCHED THEN UPDATE SET [amount] = src.[amount]', ddlType: { id: 'UNIQUEIDENTIFIER PRIMARY KEY', json: 'NVARCHAR(MAX)', ts: 'DATETIMEOFFSET' }, goConstructor: 'orm.SQLServerDialect()' },
  { id: 'oracle', name: 'Oracle', category: 'OLTP', quote: ['"', '"'], placeholder: (n) => `:p${n}`, timeTravelTs: (ts) => `AS OF TIMESTAMP TIMESTAMP '${ts}'`, upsert: 'MERGE INTO "events" ... WHEN MATCHED THEN UPDATE SET "amount" = src."amount"', ddlType: { id: 'VARCHAR2(36) PRIMARY KEY', json: 'JSON', ts: 'TIMESTAMP WITH TIME ZONE' }, goConstructor: 'orm.OracleDialect()' },
  { id: 'snowflake', name: 'Snowflake', category: 'Warehouse', quote: ['"', '"'], placeholder: () => '?', timeTravelTs: (ts) => `AT(TIMESTAMP => '${ts}'::TIMESTAMP_TZ)`, externalScan: (u) => `FROM '${u}' (FILE_FORMAT => 'PARQUET')`, upsert: 'MERGE INTO "events" ...', ddlType: { id: 'VARCHAR PRIMARY KEY', json: 'VARIANT', ts: 'TIMESTAMP_TZ' }, goConstructor: 'orm.SnowflakeDialect()' },
  { id: 'bigquery', name: 'BigQuery', category: 'Warehouse', quote: ['`', '`'], placeholder: () => '?', timeTravelTs: (ts) => `FOR SYSTEM_TIME AS OF TIMESTAMP '${ts}'`, upsert: 'MERGE INTO `events` ...', ddlType: { id: 'STRING', json: 'JSON', ts: 'TIMESTAMP', extra: 'PARTITION BY DATE(created_at) CLUSTER BY tenant_id' }, goConstructor: 'orm.BigQueryDialect()' },
  { id: 'redshift', name: 'Amazon Redshift', category: 'Warehouse', quote: ['"', '"'], placeholder: (n) => `$${n}`, upsert: 'MERGE INTO "events" ...', ddlType: { id: 'VARCHAR(36)', json: 'SUPER', ts: 'TIMESTAMPTZ', extra: 'DISTKEY(tenant_id) SORTKEY(created_at)' }, goConstructor: 'orm.RedshiftDialect()' },
  { id: 'synapse', name: 'Azure Synapse', category: 'Warehouse', quote: ['[', ']'], placeholder: (n) => `@p${n}`, upsert: 'MERGE INTO [events] ...', ddlType: { id: 'NVARCHAR(36)', json: 'NVARCHAR(MAX)', ts: 'DATETIMEOFFSET', extra: 'WITH (DISTRIBUTION = HASH(tenant_id), CLUSTERED COLUMNSTORE INDEX)' }, goConstructor: 'orm.SynapseDialect()' },
  { id: 'databricks', name: 'Databricks SQL', category: 'Lakehouse', quote: ['`', '`'], placeholder: () => '?', timeTravelVersion: (v) => `VERSION AS OF ${v}`, timeTravelTs: (ts) => `TIMESTAMP AS OF '${ts}'`, externalScan: (u) => `parquet.\`${u}\``, upsert: 'MERGE INTO `events` ...', ddlType: { id: 'STRING', json: 'VARIANT', ts: 'TIMESTAMP', extra: 'USING DELTA' }, goConstructor: 'orm.DatabricksDialect()' },
  { id: 'iceberg', name: 'Apache Iceberg', category: 'Lakehouse', quote: ['"', '"'], placeholder: () => '?', timeTravelVersion: (v) => `FOR VERSION AS OF ${v}`, timeTravelTs: (ts) => `FOR TIMESTAMP AS OF TIMESTAMP '${ts}'`, upsert: 'MERGE INTO "events" ...', ddlType: { id: 'STRING', json: 'STRING', ts: 'TIMESTAMPTZ', extra: 'USING iceberg PARTITIONED BY (days(created_at))' }, goConstructor: 'orm.IcebergDialect()' },
  { id: 'delta', name: 'Delta Lake', category: 'Lakehouse', quote: ['`', '`'], placeholder: () => '?', timeTravelVersion: (v) => `VERSION AS OF ${v}`, timeTravelTs: (ts) => `TIMESTAMP AS OF '${ts}'`, upsert: 'MERGE INTO `events` ...', ddlType: { id: 'STRING', json: 'STRING', ts: 'TIMESTAMP', extra: 'USING DELTA' }, goConstructor: 'orm.DeltaLakeDialect()' },
  { id: 'trino', name: 'Trino / Presto', category: 'Lakehouse', quote: ['"', '"'], placeholder: () => '?', timeTravelVersion: (v) => `FOR VERSION AS OF ${v}`, timeTravelTs: (ts) => `FOR TIMESTAMP AS OF TIMESTAMP '${ts}'`, upsert: 'MERGE INTO "events" ...', ddlType: { id: 'VARCHAR', json: 'JSON', ts: 'TIMESTAMP(6) WITH TIME ZONE' }, goConstructor: 'orm.TrinoDialect()' },
  { id: 'athena', name: 'AWS Athena', category: 'Lakehouse', quote: ['"', '"'], placeholder: () => '?', timeTravelVersion: (v) => `FOR VERSION AS OF ${v}`, upsert: 'MERGE INTO "events" ...', ddlType: { id: 'STRING', json: 'STRING', ts: 'TIMESTAMP', extra: "TBLPROPERTIES ('table_type'='ICEBERG')" }, goConstructor: 'orm.AthenaDialect()' },
  { id: 'spark', name: 'Spark SQL', category: 'Lakehouse', quote: ['`', '`'], placeholder: () => '?', timeTravelVersion: (v) => `VERSION AS OF ${v}`, externalScan: (u) => `parquet.\`${u}\``, upsert: 'MERGE INTO `events` ...', ddlType: { id: 'STRING', json: 'STRING', ts: 'TIMESTAMP', extra: 'USING PARQUET' }, goConstructor: 'orm.SparkSQLDialect()' },
  { id: 'fabric', name: 'Microsoft Fabric', category: 'Lakehouse', quote: ['[', ']'], placeholder: (n) => `@p${n}`, upsert: 'MERGE INTO [events] ...', ddlType: { id: 'VARCHAR(36)', json: 'VARCHAR(MAX)', ts: 'DATETIME2(6)' }, goConstructor: 'orm.FabricDialect()' },
  { id: 'clickhouse', name: 'ClickHouse', category: 'Analytical', quote: ['`', '`'], placeholder: () => '?', upsert: 'INSERT INTO `events` ... (ReplacingMergeTree)', ddlType: { id: 'UUID', json: 'JSON', ts: 'DateTime64(3)', extra: 'ENGINE = MergeTree() ORDER BY (tenant_id, created_at)' }, goConstructor: 'orm.ClickHouseDialect()' },
  { id: 'duckdb', name: 'DuckDB / MotherDuck', category: 'Analytical', quote: ['"', '"'], placeholder: (n) => `$${n}`, externalScan: (u) => `read_parquet('${u}')`, upsert: 'ON CONFLICT ("id") DO UPDATE SET "amount" = EXCLUDED."amount"', ddlType: { id: 'UUID PRIMARY KEY', json: 'JSON', ts: 'TIMESTAMPTZ' }, goConstructor: 'orm.DuckDBDialect()' },
  { id: 'starrocks', name: 'StarRocks / Doris', category: 'Analytical', quote: ['`', '`'], placeholder: () => '?', upsert: 'INSERT INTO `events` ... (PRIMARY KEY)', ddlType: { id: 'VARCHAR(36)', json: 'JSON', ts: 'DATETIME', extra: 'PRIMARY KEY (id) DISTRIBUTED BY HASH(id)' }, goConstructor: 'orm.StarRocksDialect()' },
]

const selectedId = ref('snowflake')
const useTimeTravel = ref(true)
const timeTravelMode = ref<'version' | 'timestamp'>('version')
const useExternalScan = ref(false)
const limitRows = ref(25)
const copied = ref(false)

const dialect = computed<DialectSpec>(() => DIALECTS.find((d) => d.id === selectedId.value) ?? DIALECTS[0]!)

function qIdent(name: string) {
  const [l, r] = dialect.value.quote
  return `${l}${name}${r}`
}

const generatedSQL = computed(() => {
  const d = dialect.value
  const p1 = d.placeholder(1)
  const p2 = d.placeholder(2)
  const fromTarget =
    useExternalScan.value && d.externalScan
      ? d.externalScan('s3://forest-lake/events/2026/*.parquet')
      : qIdent('events')

  let tt = ''
  if (useTimeTravel.value) {
    if (timeTravelMode.value === 'version' && d.timeTravelVersion) {
      tt = ` ${d.timeTravelVersion('42')}`
    } else if (d.timeTravelTs) {
      tt = ` ${d.timeTravelTs('2026-12-23T00:00:00Z')}`
    } else if (d.timeTravelVersion) {
      tt = ` ${d.timeTravelVersion('42')}`
    }
  }

  const limitClause =
    d.id === 'mssql' || d.id === 'oracle' || d.id === 'synapse'
      ? `OFFSET 0 ROWS FETCH NEXT ${limitRows.value} ROWS ONLY`
      : `LIMIT ${limitRows.value}`

  return `-- Dialect: ${d.name} (${d.category})
SELECT ${qIdent('id')}, ${qIdent('tenant_id')}, ${qIdent('amount')}, ${qIdent('created_at')}
FROM ${fromTarget}${tt}
WHERE ${qIdent('tenant_id')} = ${p1}
  AND ${qIdent('amount')} >= ${p2}
ORDER BY ${qIdent('created_at')} DESC
${limitClause};`
})

const generatedDDL = computed(() => {
  const d = dialect.value
  return `CREATE TABLE IF NOT EXISTS ${qIdent('events')} (
  ${qIdent('id')} ${d.ddlType.id},
  ${qIdent('tenant_id')} VARCHAR(64) NOT NULL,
  ${qIdent('amount')} DOUBLE PRECISION NOT NULL,
  ${qIdent('meta')} ${d.ddlType.json},
  ${qIdent('created_at')} ${d.ddlType.ts} NOT NULL
)${d.ddlType.extra ? `\n${d.ddlType.extra}` : ''};`
})

const generatedGo = computed(() => {
  const d = dialect.value
  const lines = [
    `q := orm.From[Event]("events").`,
    `    Select("id", "tenant_id", "amount", "created_at").`,
  ]
  if (useExternalScan.value && d.externalScan) {
    lines[0] = `q := orm.FromExternal[Event]("s3://forest-lake/events/2026/*.parquet", orm.FormatParquet).`
  }
  if (useTimeTravel.value && (d.timeTravelVersion || d.timeTravelTs)) {
    lines.push(
      timeTravelMode.value === 'version' && d.timeTravelVersion
        ? `    AsOfVersion(42).`
        : `    AsOfTimestamp(time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)).`,
    )
  }
  lines.push(
    `    Where(orm.Col[string]("tenant_id").Eq("acme"), orm.Col[float64]("amount").Gte(100)).`,
    `    OrderBy(orm.Desc("created_at")).`,
    `    Limit(${limitRows.value})`,
    ``,
    `sql, args := q.Build(${d.goConstructor})`,
    `for row, err := range orm.Stream[Event](ctx, db, sql, args...) { /* iter.Seq2 */ }`,
  )
  return lines.join('\n')
})

async function copySQL() {
  try {
    await navigator.clipboard.writeText(`${generatedSQL.value}\n\n${generatedDDL.value}`)
    copied.value = true
    setTimeout(() => (copied.value = false), 1500)
  } catch {
    // ignore
  }
}
</script>

<template>
  <div class="space-y-5">
    <!-- Header Banner -->
    <div class="flex flex-wrap items-center justify-between gap-4 rounded-2xl border border-[var(--border)] bg-[var(--bg-subtle)]/50 p-4">
      <div class="flex items-center gap-3">
        <LandmarkBadge landmark="waterfall" :size="48" />
        <div>
          <h3 class="text-base font-extrabold text-[var(--text)]">21-Dialect ORM &amp; Data Lake SQL Switcher</h3>
          <p class="text-xs text-[var(--text-muted)]">
            Write one typed Go query — Forest compiles exact quoting, parameter bindings, Time Travel, and lakehouse DDL.
          </p>
        </div>
      </div>

      <button
        type="button"
        class="inline-flex cursor-pointer items-center gap-1.5 rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] px-3 py-1.5 text-xs font-semibold text-[var(--text)] transition hover:border-[var(--accent)]"
        @click="copySQL"
      >
        <Check v-if="copied" class="h-3.5 w-3.5 text-emerald-400" />
        <Copy v-else class="h-3.5 w-3.5 text-[var(--accent-bright)]" />
        {{ copied ? 'Copied SQL + DDL' : 'Copy SQL + DDL' }}
      </button>
    </div>

    <!-- Dialect Picker Pills (All 21!) -->
    <div class="flex flex-wrap gap-1.5">
      <button
        v-for="d in DIALECTS"
        :key="d.id"
        type="button"
        class="cursor-pointer rounded-xl border px-2.5 py-1.5 text-xs font-semibold transition"
        :class="
          selectedId === d.id
            ? 'border-[var(--accent-bright)] bg-[var(--accent)] text-white shadow-sm'
            : 'border-[var(--border)] bg-[var(--bg-elevated)] text-[var(--text-muted)] hover:border-[var(--border-strong)] hover:text-[var(--text)]'
        "
        @click="selectedId = d.id"
      >
        {{ d.name }}
        <span class="ml-1 font-mono text-[9px] opacity-75">{{ d.category }}</span>
      </button>
    </div>

    <!-- Query Toggles -->
    <div class="flex flex-wrap items-center gap-3 rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] px-4 py-3 text-xs">
      <label class="inline-flex cursor-pointer items-center gap-2 font-medium text-[var(--text)]">
        <input v-model="useTimeTravel" type="checkbox" class="accent-emerald-500" />
        <Clock class="h-3.5 w-3.5 text-[var(--water)]" />
        Time Travel
      </label>

      <div v-if="useTimeTravel" class="inline-flex rounded-lg border border-[var(--border)] bg-[var(--bg-subtle)] p-0.5 font-mono text-[11px]">
        <button
          type="button"
          class="cursor-pointer rounded-md px-2 py-0.5"
          :class="timeTravelMode === 'version' ? 'bg-[var(--accent)] text-white' : 'text-[var(--text-muted)]'"
          @click="timeTravelMode = 'version'"
        >
          Version #42
        </button>
        <button
          type="button"
          class="cursor-pointer rounded-md px-2 py-0.5"
          :class="timeTravelMode === 'timestamp' ? 'bg-[var(--accent)] text-white' : 'text-[var(--text-muted)]'"
          @click="timeTravelMode = 'timestamp'"
        >
          Timestamp
        </button>
      </div>

      <label class="inline-flex cursor-pointer items-center gap-2 font-medium text-[var(--text)]">
        <input v-model="useExternalScan" type="checkbox" class="accent-emerald-500" />
        <Layers class="h-3.5 w-3.5 text-[var(--gold)]" />
        External Parquet Scan (DuckDB / Spark / Snowflake / Databricks)
      </label>

      <label class="ml-auto inline-flex items-center gap-2 font-mono text-[11px] text-[var(--text-muted)]">
        LIMIT
        <input v-model.number="limitRows" type="range" min="5" max="100" step="5" class="w-24 accent-emerald-500" />
        <span class="font-bold text-[var(--text)]">{{ limitRows }}</span>
      </label>
    </div>

    <!-- Side-by-side Go + Compiled SQL / DDL -->
    <div class="grid gap-4 lg:grid-cols-2">
      <div class="overflow-hidden rounded-2xl border border-[var(--border)] bg-[var(--bg-code)]">
        <div class="flex items-center justify-between border-b border-emerald-500/15 bg-emerald-500/5 px-4 py-2 font-mono text-[11px] text-emerald-300">
          <span class="inline-flex items-center gap-1.5"><Database class="h-3.5 w-3.5" /> Go Typed Query (orm.From[Event])</span>
          <span>Zero Reflection</span>
        </div>
        <pre class="overflow-x-auto p-4 font-mono text-xs leading-relaxed text-emerald-100"><code>{{ generatedGo }}</code></pre>
      </div>

      <div class="space-y-4">
        <div class="overflow-hidden rounded-2xl border border-[var(--border)] bg-[var(--bg-code)]">
          <div class="flex items-center justify-between border-b border-sky-500/20 bg-sky-500/10 px-4 py-2 font-mono text-[11px] text-sky-300">
            <span>Compiled SQL · {{ dialect.name }}</span>
            <span>{{ dialect.category }}</span>
          </div>
          <pre class="overflow-x-auto p-4 font-mono text-xs leading-relaxed text-sky-100"><code>{{ generatedSQL }}</code></pre>
        </div>

        <div class="overflow-hidden rounded-2xl border border-[var(--border)] bg-[var(--bg-code)]">
          <div class="flex items-center justify-between border-b border-amber-500/20 bg-amber-500/10 px-4 py-2 font-mono text-[11px] text-amber-300">
            <span>Compiled Table DDL &amp; Upsert Strategy</span>
            <span>Pure Go Schema</span>
          </div>
          <pre class="overflow-x-auto p-4 font-mono text-xs leading-relaxed text-amber-100"><code>{{ generatedDDL }}

-- Upsert: {{ dialect.upsert }}</code></pre>
        </div>
      </div>
    </div>
  </div>
</template>
