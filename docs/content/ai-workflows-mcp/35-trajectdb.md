# Trace AI runs with TrajectDB

Follow a request from the assistant through its model and tool calls. Send metadata to TrajectDB, read it from another process and record a versioned score on the span you evaluated.

## Check the connection

Use **Forest v0.6.0 or later** for these commands and packages. For an existing application, [check the installed CLI and library versions](/docs/upgrading#identify-the-current-version) first. The example was tested with [TrajectDB v1.13.2](https://github.com/future-agi/trajectdb/releases/tag/v1.13.2) on loopback.

Start an authenticated instance using the [TrajectDB server instructions](https://github.com/future-agi/trajectdb). Use a disposable project for the demo. Supply credentials through your process manager or secret store. The CLI never needs keys in its command line.

| Variable | Purpose |
| --- | --- |
| `TRAJECTDB_URL` | Server base URL. Defaults to `http://127.0.0.1:4318`. Use HTTPS off loopback. |
| `TRAJECTDB_PROJECT_ID` | Required project. Use letters, digits, underscores, dots or hyphens, starting with a letter, digit or underscore. Maximum 128 characters. |
| `TRAJECTDB_API_KEY` | Writer credential. Publishing a grade also needs permission to look up the target span. |
| `TRAJECTDB_READ_KEY` | Preferred by read commands and MCP. They fall back to the API key when absent. Give a read-only agent just this key. |
| `OTEL_SERVICE_NAME` | A non-sensitive service identifier. Defaults to `forest`. |

From the Forest root, set the URL and project to match your instance. With the keys already in the environment, check both node readiness and span query permission.

```bash
make cli
export TRAJECTDB_URL=http://127.0.0.1:4318
export TRAJECTDB_PROJECT_ID=trail_demo
./bin/forest traces check
```

Expect `{"query":true,"ready":true}`. An empty project is fine. The check does not create a trace or test write permissions.

## Publish and inspect a synthetic run

```bash
./bin/forest traces demo --publish
./bin/forest traces recent --limit 5
```

Copy the `trace_id` from the demo report into the shell variable `TRACE_ID`. IDs are 32 lowercase hexadecimal characters. The read commands output JSON and never run models or tools.

```bash
./bin/forest traces show "$TRACE_ID"
./bin/forest traces scores "$TRACE_ID"
```

For a script with `jq`, capture it directly with `TRACE_ID=$(./bin/forest traces demo --publish | jq -r .trace_id)`. Each demo invocation creates a new trace.

The sample produces seven spans. Look for a workflow, an agent, two steps, two model calls and one `trail_status` tool. Follow `parent_span_id` to see which step made the call. In `recent`, the two model calls total 14 input and 7 output tokens. Parent summaries do not inflate this count. The score is `trail_check`, version `v1`. Its `span_id` matches the workflow's `root_span_id` in the report.

| Command | Result |
| --- | --- |
| `traces recent` | Newest traces with start and end timestamps, span and error counts, tokens and cost. Defaults to 10, up to 100. |
| `traces show` | Ordered spans with parent IDs, timing, status and available model or tool identifiers. Check `truncated` when a trace exceeds 200 spans. |
| `traces scores` | Up to 100 numeric, versioned programmatic grades on visible spans. An empty list can mean no visible grades. |

A cost of zero in an aggregate may mean there was no estimate. For a release gate, use [offline trajectory checks](/docs/ai-workflows-mcp/trajectory-checks) on the original complete Forest trace. The selected columns in `traces show` are meant for inspection and cannot reconstruct that file.

## Attach a grade to a model evaluation

Create the client and exporter once for a batch. The following helper uses [CompareTraced](/reference/eval#CompareTraced) to obtain the trace and span IDs of each graded case. A failed threshold still has a score worth recording. Keep the error after saving it.

```go
// Requires Forest after v0.5.0.
package example

import (
    "context"
    "errors"
    "time"

    "github.com/nuulabhq/goforest/ai"
    "github.com/nuulabhq/goforest/eval"
    "github.com/nuulabhq/goforest/trace"
    "github.com/nuulabhq/goforest/trajectdb"
)

func GradeTrail(ctx context.Context) (err error) {
    db, err := trajectdb.FromEnv()
    if err != nil {
        return err
    }
    out, err := db.Exporter()
    if err != nil {
        return err
    }
    defer func() {
        stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
        defer cancel()
        err = errors.Join(err, out.Shutdown(stop))
    }()

    run := trace.WithAdditionalRecorder(ctx, out)
    cases := []eval.Case{{Input: "Classify a trail closure.", Expected: "trails"}}
    variants := []eval.Variant{{Name: "router", Model: ai.NewFakeModel().RespondText("trails")}}
    reports, gateErr := eval.CompareTraced(run, cases, variants, eval.Exact, 1)
    if flushErr := out.Flush(ctx); flushErr != nil {
        return errors.Join(gateErr, flushErr)
    }
    if out.Dropped() > 0 {
        return errors.Join(gateErr, errors.New("incomplete trace export"))
    }
    for _, report := range reports {
        for _, item := range report.Results {
            score := trajectdb.Score{
                TraceID: item.TraceID, SpanID: item.SpanID,
                Name: "routing_exact", Version: "v1",
                Value: item.Score, Pass: item.Score == 1,
            }
            if writeErr := db.WriteScore(ctx, score); writeErr != nil {
                return errors.Join(gateErr, writeErr)
            }
        }
    }
    return gateErr
}
```

`Flush` sends queued spans before `WriteScore` checks that the target is visible to the same project. Keep the trace ID, span ID, metric name and version unchanged to correct a grade. Bump the version when changing the evaluator. Score values must be between 0 and 1. Keep the full evaluation report private because it contains the cases and answers.

## Let an agent investigate a failure

Start the [CLI MCP server](/docs/cli-deployment/agent-cli) with a project-scoped reader key. The project comes from the server environment, independently of the working directory. Leave the writer key out of this process.

```bash
./bin/forest mcp serve --root /absolute/path/to/app --read-only --trajectdb
```

Ask the agent to list recent traces, follow the parent links in one failed run and show its grades. The corresponding tools are `forest_traces_recent`, `forest_trace_show` and `forest_trace_scores`. They accept a limit or a trace ID. The server chooses the project, URL and query. These tools cannot submit arbitrary SQL, update scores or retrieve prompt text. To add them to your own server, call [trajectdb.RegisterMCPTools](/reference/trajectdb#RegisterMCPTools) with a reader client. Enforce project access on the database as well.

## Diagnose an empty or failed export

- A failed readiness check points to the base URL, TLS or node health. Omit `/v1/traces` from `TRAJECTDB_URL`. Redirects are refused.
- HTTP 401 or 403 on a query means the credential needs attention. Verify the selected reader key. A successful check does not authorize ingestion.
- If a trace is present but the grade is missing, check the **writer's** span query and score permissions, then use the exact span ID. If indexing lags, retry the same score after the span becomes visible.
- To verify a disposable instance with the built-in tests, run `FOREST_TEST_TRAJECTDB=1 go test -count=1 -run TrajectDB ./trajectdb ./cmd/forest`. This writes synthetic data. The regular suite leaves external databases alone.

For the same metadata in Langfuse, Phoenix or an OpenTelemetry collector, follow [AI trace exporters](/docs/ai-workflows-mcp/ai-tracing).
