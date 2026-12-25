# Export AI traces without prompts

Find the slow model attempt or failing tool behind an HTTP request. Export timing, parent links, names and usage to TrajectDB, Phoenix, Langfuse or your OpenTelemetry collector while keeping messages out of the export queue.

## Connect an HTTP application

The `aitrace` package requires [Forest v0.6.0 or later](/docs/upgrading#v060-cli-and-application-updates). Choose a destination explicitly. For a local Phoenix instance on its default HTTP port, use these settings.

```bash
export FOREST_AI_BACKEND=phoenix
export PHOENIX_COLLECTOR_ENDPOINT=http://127.0.0.1:6006
export PHOENIX_PROJECT_NAME=trail-service
export OTEL_SERVICE_NAME=trails
```

In your starter's `run` function, replace `app.UseInterceptors(trace.Interceptor())` with this block. Add imports for `github.com/nuulabhq/goforest/aitrace` and `time`. Keep the existing `app.ListenContext` call at the end of the function.

```go
out, err := aitrace.FromEnv()
if err != nil {
    return err
}
defer func() {
    stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
    defer cancel()
    if err := out.Shutdown(stop); err != nil {
        log.Printf("trace shutdown failed: %v", err)
    }
}()
app.UseInterceptors(aitrace.Interceptor(out))
```

This interceptor already creates an HTTP span. Installing the regular trace interceptor alongside it would create two. Pass `c.Context()` to `ai.GenerateText` and downstream tools. Send a request to your application and find its `X-Trace-ID` in the collector. A worker outside the request can use `run := trace.WithAdditionalRecorder(ctx, out)` and pass `run` to the agent. Share the exporter across requests and stop it once.

## Choose the destination

Set `FOREST_AI_BACKEND` to one of the four values below.

| Backend | Settings | Transport |
| --- | --- | --- |
| `trajectdb` | `TRAJECTDB_URL`, `TRAJECTDB_PROJECT_ID` and `TRAJECTDB_API_KEY` | OTLP/HTTP JSON. The [TrajectDB client](/docs/ai-workflows-mcp/trajectdb) also supports queries and scores. |
| `langfuse` | `LANGFUSE_BASE_URL` for your region or instance, `LANGFUSE_PROJECT_ID` and `LANGFUSE_SECRET_KEY` | HTTP protobuf at `/api/public/otel/v1/traces` with bearer authorization, project ID and ingestion version 4. See [Langfuse OTLP settings](https://langfuse.com/integrations/native/opentelemetry). |
| `phoenix` | `PHOENIX_COLLECTOR_ENDPOINT`, `PHOENIX_PROJECT_NAME` and `PHOENIX_API_KEY` when authentication is enabled | HTTP protobuf at `/v1/traces`. Uses the [OpenInference project attribute](https://arize.com/docs/phoenix/integrations/platforms/truefoundry). The default project is `forest`. |
| `otlp` | `OTEL_EXPORTER_OTLP_ENDPOINT`, optional `OTEL_EXPORTER_OTLP_PROTOCOL`, `OTEL_EXPORTER_OTLP_HEADERS` and their trace-specific overrides | Defaults to `http/json`. Select `http/protobuf` or `grpc` for a collector expecting that transport. |

Set `OTEL_SERVICE_NAME` to distinguish services. Give a gRPC collector an HTTP or HTTPS origin with its port and no path. For HTTP use a base URL or a URL ending in `/v1/traces`. Supply header pairs as `key=value,key2=value2` with literal values. The trace-specific endpoint and protocol take precedence, and trace-specific headers override matching keys. Credentials belong in the server environment. The presets allow plaintext HTTP only on loopback, reject URL credentials and query strings, and refuse redirects.

## Understand what leaves the application

[AIMetadataSpan](/reference/trace#AIMetadataSpan) builds a separate span before queuing. It keeps timing, parent relationships, status, recognized identifiers, operation kinds and reported measurements. Model calls carry the usage. Summaries on parent spans are excluded to avoid counting it twice. Model, tool and agent attributes use OpenTelemetry GenAI and OpenInference names where applicable.

- Prompts, completions, arbitrary names, events, tool arguments, tool results and error text are excluded.
- Use stable, non-sensitive identifiers for agents, projects, services, tools, provider names, models and evaluation variants. A secret used as a name can look like a valid identifier.
- The interceptor preserves existing recorders. A local memory store, a raw file recorder or your own log statements may still contain content. The starter's `trace.Module()` also mounts a local trace API. Remove that module if you only need the external exporter, or configure its store and routes explicitly. Review [trace retention](/docs/observability-benchmarks/tracing) before exposing a service.

## Verify delivery

[FromEnv](/reference/aitrace#FromEnv) checks configuration and starts a background queue. It does not contact the service until there is data to send. Check `out.Exported()`, `out.Dropped()` and `out.Err()` during operation. A full queue or a rejected batch can drop spans. Call `out.Flush(ctx)` before an immediate read and check the error. Use a fresh, bounded shutdown context after the request context has been cancelled.

The checkout has a local transport test for all four configurations. It decodes the requests, checks collector headers and verifies that a second, local recorder still receives both spans.

```bash
go test -count=1 ./aitrace -run TestHTTPInteroperability
```

For a repeatable check of tool usage and costs, run the [offline evaluator](/docs/ai-workflows-mcp/trajectory-checks) before publishing a score.
