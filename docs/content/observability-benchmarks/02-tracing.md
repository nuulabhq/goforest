# Request tracing

Follow one job through a failed lookup and a successful fallback, then search for the error even though the visitor received a valid response.

## Connect a result to the work that produced it

A trail report sometimes comes from yesterday’s cache. The HTTP request succeeds, but a station lookup just failed. [Metrics](/docs/observability-benchmarks/metrics) can tell you how often a failure happens if you count it. A trace can show which lookup failed, where the application chose a fallback and what else happened during the same operation.

A trace groups spans by trace ID. Each span has a separate span ID, a name, timing information and a status. Pass the context returned by [trace.Start](/reference/trace#Start) to the next operation. Its span then records the parent’s span ID. Passing the original context again can turn the lookup into a separate trace.

## Trace a fallback in the report service

Both operations belong to the same job. The station fails first, then the cache supplies a report. The tree shows parentage, while timestamps tell you the order.

```mermaid
flowchart TD
    A["publish-report · success"] --> B["station.lookup"]
    A --> C["report.cached"]
    B --> D["Error · offline"]
    C --> E["Success · 12h old"]
```

Pass the job context into each branch. End the lookup span with the actual error before trying the cache. Keep the final job result separate so a successful fallback remains visible.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest/trace"
)

type ReadReport func(context.Context) (string, error)

func Report(ctx context.Context, live, cached ReadReport) (text string, err error) {
	ctx, job := trace.Start(ctx, trace.KindJob, "publish-report")
	defer func() { job.End(err) }()

	lookupCtx, lookup := trace.Start(ctx, trace.KindStep, "station.lookup")
	text, err = live(lookupCtx)
	lookup.End(err)
	if err == nil {
		return text, nil
	}

	cacheCtx, fallback := trace.Start(ctx, trace.KindStep, "report.cached")
	fallback.AddEvent("fallback", map[string]any{"source": "station"})
	text, err = cached(cacheCtx)
	fallback.End(err)
	return text, err
}
```

The deferred function reads the named return value `err` when `Report` exits. Writing `defer job.End(err)` would capture the initial nil value. You would lose a failed cache read in the parent span.

```go
store := trace.NewMemoryStore(100)
ctx := trace.WithRecorder(context.Background(), store)
text, err := Report(ctx, station.Read, archive.Read)
failures := store.Search(trace.Query{Status: trace.StatusError})
```

An empty `failures` slice is expected for a successful live read. With a failed live read and a healthy archive, the result is usable and the trace still contains a failed step.

## Record and query a complete trace

Save this in `report_test.go` and run `go test -run '^TestReportTrace$' -v`. [WithRecorder](/reference/trace#WithRecorder) scopes the recorder to this context. The test can run alongside other tests without modifying the global recorder.

```go
package example_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nuulabhq/goforest/trace"
)

func TestReportTrace(t *testing.T) {
	store := trace.NewMemoryStore(10)
	ctx := trace.WithRecorder(context.Background(), store)
	jobCtx, job := trace.Start(ctx, trace.KindJob, "publish-report",
		trace.WithAttrs(map[string]any{"park": "cedar"}))

	_, station := trace.Start(jobCtx, trace.KindStep, "station.lookup")
	station.End(errors.New("station offline"))

	_, cached := trace.Start(jobCtx, trace.KindStep, "report.cached")
	cached.AddEvent("fallback", map[string]any{"age_hours": 12})
	cached.End(nil)
	job.SetOutput("published with timestamp")
	job.End(nil)

	failed, ok := store.Span(job.TraceID, station.SpanID)
	if !ok || failed.Status != trace.StatusError || failed.ParentID != job.SpanID {
		t.Fatalf("unexpected lookup %+v", failed)
	}
	fallback, ok := store.Span(job.TraceID, cached.SpanID)
	if !ok || fallback.ParentID != job.SpanID || len(fallback.Events) != 1 {
		t.Fatalf("unexpected fallback %+v", fallback)
	}
	matches := store.Search(trace.Query{Status: trace.StatusError})
	if len(matches) != 1 || matches[0].Errors != 1 ||
		matches[0].Root.Status != trace.StatusOK {
		t.Fatalf("unexpected matches %+v", matches)
	}
}
```

The lookup and cache read are siblings. Each receives `jobCtx`, and the cache read starts after the lookup ends. Searching for error status still finds the trace whose root succeeded. Use that distinction when a dashboard shows a successful HTTP response but a user reports outdated data.

## End spans with the actual outcome

Every started span needs a corresponding [End](/reference/trace#Span.End). A nil error marks success, an ordinary error marks failure and cancellation is represented separately. For a function with a named error result, `defer func() { span.End(err) }()` reads the final error on return. Writing `defer span.End(err)` evaluates the argument immediately and can mark failures as successes.

Use an event for a decision within an operation, for example a retry or a switch to cached data. Use a child span for a separate timed operation. Keep names stable across requests. Put bounded details such as the park code in attributes, and avoid recording raw form inputs or response bodies. Store identifiers that help operators investigate without exposing visitor details.

## Carry the trace across a boundary

[trace.Interceptor](/reference/trace#Interceptor) reads a valid incoming `traceparent`, starts an HTTP span and installs the resulting context on the Forest request. With a recorded span, the response includes `X-Trace-ID`. Pass `c.Context()` into service calls.

For an outgoing HTTP request, use [InjectHeader](/reference/trace#InjectHeader) with the current context and the request headers. For a message with string metadata, use [Inject](/reference/trace#Inject) on the producer and [ExtractOption](/reference/trace#ExtractOption) as a start option on the consumer. Each process needs a recorder. Carrying the identifiers does not move the stored spans between processes.

## Choose a recorder and retention window

For model requests, [use the metadata-only AI exporter](/docs/ai-workflows-mcp/ai-tracing) to keep prompts and tool payloads out of the remote collector. Existing in-memory and file recorders keep their own retention and content settings.

| Setup | Behavior |
| --- | --- |
| No recorder in the context or globally | `Start` returns a nil span. Methods such as `End` are nil-safe. Guard direct field access such as `span.TraceID`. |
| [NewMemoryStore](/reference/trace#NewMemoryStore) with a positive limit | Keeps that many traces and evicts the oldest when over capacity. A nonpositive limit selects 2,000. |
| [Module](/reference/trace#Module) without options | Creates a 1,000-trace store, registers it globally and mounts `/api/traces`. |
| Module with explicit [ModuleOptions](/reference/trace#ModuleOptions) | Set `MountAPI` and `SetGlobal` explicitly. Their zero values disable those behaviors. |

Keep the trace API restricted to operators. Use [SearchPage](/reference/trace#MemoryStore.SearchPage) for a large result set. Pass its `Next` cursor as `Before` to fetch older results. An empty cursor marks the end. Live subscribers can miss updates when their buffers fill, so retrieve the stored trace by ID for a complete view while it remains in memory.

## Verify a missing parent or span

Check recorder selection, context propagation and retention in that order. A discarded context produces a disconnected span. An expired trace can disappear from a small store during heavy traffic. The [URL shortener example](/examples/06_url_shortener) shows a shared recorder and HTTP interceptor. Run these local tests for tree links, eviction and header propagation.

```bash
go test -count=1 -v ./trace -run '^Test(NoRecorderIsNoop|TreeAndStore|RemoteParentAndEviction|Propagation)$'
```
