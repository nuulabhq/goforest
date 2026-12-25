# Trace a batch through workers and an export

Run TimberETL and reconcile the number of inputs, queued jobs, processed rows, daily metrics and exported records.

## Inspect a two-row import

From the repository root, build the program and run it in a new working directory. The binary uses a local SQLite file. A fresh directory keeps earlier imports out of your counts.

```bash
work=$(mktemp -d)
(cd examples && go build -o "$work/etl" ./18_data_etl_pipeline)
(cd "$work" && PORT=127.0.0.1:8088 ./etl)
```

In another terminal, post one row from each of two sources. The outer body is JSON. The inner `payload_json` field is itself a **string** containing JSON. This lets the workflow validate a raw payload after insertion.

```bash
api=http://127.0.0.1:8088/api/v1
curl -fsS "$api/events/batch" --json '{
  "events":[
    {"source":"web","payload_json":"{\"seq\":1,\"ok\":true}"},
    {"source":"mobile","payload_json":"{\"seq\":2,\"ok\":true}"}
  ]
}'
curl -fsS -X POST "$api/etl/run"
curl -fsS "$api/events/export"
```

The first response should report two inserted rows. The next one should report two valid payloads, two sources and one queued job. The export is newline-delimited JSON. If any row is still unprocessed, repeat only the export. Resubmitting the batch would change the input.

The daily metrics endpoint reads a separate aggregation updated by a scheduled job. The larger scenario below invokes that job explicitly. Stop this server with **Ctrl+C** before starting a fresh run.

## Establish the input

In [the ETL example](/examples/18_data_etl_pipeline) open `app_e2e_test.go`. The fixture supplies ten web events, nine mobile events and six IoT events. Each includes a JSON payload with a sequence number. The test uses SQLite in memory and loopback HTTP. It exercises the orchestration locally without requiring warehouse credentials.

```bash
cd examples
go test -count=1 -v ./18_data_etl_pipeline -run '^TestTimberETLBatchWorkflowCompactionAndStreamE2E$'
```

The test posts all 25 records to `/api/v1/events/batch`. Its first assertion is the inserted count. An ingest mismatch at this point cannot be repaired by waiting longer for workers.

## Distinguish dispatch from completion

Read the workflow in `app.go`. It fetches unprocessed events in ID order, validates payloads and profiles sources in parallel. The checkpoint `post_parallel_validation` follows those actions. The dispatch step splits the input into jobs.

```mermaid
flowchart TD
    A[25 raw events] --> B[Read pending rows]
    B --> C[Validate JSON]
    B --> D[Profile sources]
    C --> E[Checkpoint]
    D --> E
    E --> F[Enqueue five jobs]
    F --> G[Workers mark processed rows]
    G --> H[Compact daily metrics]
```

A completed workflow response reports 25 valid payloads, three distinct sources and five jobs enqueued. The worker pool can still be busy when that HTTP request returns. The test uses `e2e.Eventually` with a five-second deadline and a 25-millisecond polling interval to wait for the processed counter. Replacing that condition with a sleep would slow successful runs and make failures sensitive to machine load.

## Reconcile totals in two ways

After the worker check, the test triggers `compact_daily_metrics` through `Scheduler.RunNow`. This lets you test the scheduled handler without waiting for its next scheduled time. Read `/api/v1/metrics/daily` and compare both the total and each group.

A total of 25 could still be wrong if records were assigned to the wrong source. The exact distribution of 10, 9 and 6 catches that problem. The final `/api/v1/events/export` check verifies the NDJSON media type, counts lines and decodes each record. The export iterates raw events. A line count alone cannot prove that every worker finished. The test also checks the `processed` flag on every exported row.

## Test a partial final batch

In a scratch copy add one more IoT input. Change the expectations to 26 inserted, 26 valid, three sources and six jobs. The last job should have one item. Change the wait condition, IoT count, grand total and exported line count together. Run the test again. A failure confined to the sixth job points to how the dispatcher handles a remainder.

The [queue guide](/docs/ai-workflows-mcp/queues) explains payload design. [Worker retries](/docs/ai-workflows-mcp/workers) cover individual failures. For larger exports, compare this application's [streaming](/docs/orm-data/pagination) with the buffering behavior of [warehouse adapters](/docs/databases-datalakes-nosql/warehouses).
