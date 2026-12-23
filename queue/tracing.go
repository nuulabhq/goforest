package queue

import (
	"context"
	"time"

	"github.com/nuulabhq/goforest/trace"
)

// traceEnqueue records an "enqueue <type>" span under the span in ctx and
// stores its ids in job.Metadata (trace.Inject keys), so the worker's job
// span continues the caller's trace. Jobs that already carry trace ids (a
// retry, a DLQ replay, a wrapper queue delegating to an inner one) keep them.
// It returns the function that ends the span with the enqueue error.
func traceEnqueue(ctx context.Context, job *Job, queueName string, at time.Time) func(error) {
	if job == nil || trace.FromContext(ctx) == nil {
		return func(error) {}
	}
	job.mu.Lock()
	defer job.mu.Unlock()
	if _, _, ok := trace.Extract(job.Metadata); ok {
		return func(error) {}
	}
	attrs := map[string]any{trace.AttrJobID: job.ID, trace.AttrJobType: job.Type}
	if queueName != "" {
		attrs["queue"] = queueName
	}
	if job.Priority != 0 {
		attrs["priority"] = job.Priority
	}
	if at.After(time.Now()) {
		attrs["run_at"] = at.UTC().Format(time.RFC3339Nano)
	}
	_, span := trace.Start(ctx, trace.KindInternal, "enqueue "+job.Type, trace.WithAttrs(attrs))
	if job.Metadata == nil {
		job.Metadata = make(map[string]string)
	}
	tid, sid := span.IDs()
	trace.InjectIDs(tid, sid, job.Metadata)
	return span.End
}

// startJobSpan starts the job span for one handler attempt. It continues the
// trace stored on the job at enqueue (via trace.WithParent); jobs enqueued
// without a trace become roots.
func startJobSpan(ctx context.Context, job *Job, workerID string, extra map[string]any) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) {
		return ctx, nil
	}
	parentTrace, parentSpan, linked := job.traceParent()
	attrs := map[string]any{
		trace.AttrJobID:      job.ID,
		trace.AttrJobType:    job.Type,
		trace.AttrAttempt:    job.Attempts + 1,
		trace.AttrMaxRetries: job.MaxRetries,
	}
	if workerID != "" {
		attrs[trace.AttrWorkerID] = workerID
	}
	if job.Priority != 0 {
		attrs["priority"] = job.Priority
	}
	queued := job.CreatedAt
	if job.RunAt.After(queued) {
		queued = job.RunAt
	}
	if !queued.IsZero() && job.Attempts == 0 {
		attrs["queue_wait_ms"] = float64(time.Since(queued).Microseconds()) / 1000
	}
	for k, v := range extra {
		attrs[k] = v
	}
	opts := []trace.Option{trace.WithAttrs(attrs), trace.WithInput(job.Payload)}
	if linked {
		opts = append(opts, trace.WithParent(parentTrace, parentSpan))
	}
	return trace.Start(ctx, trace.KindJob, job.Type, opts...)
}

// traceParent returns the trace ids stored on the job at enqueue.
func (j *Job) traceParent() (traceID, spanID string, ok bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return trace.Extract(j.Metadata)
}

// traceDLQReplay records a DLQ replay on the caller's span (an operator's
// API request), with the trace the job belongs to.
func traceDLQReplay(ctx context.Context, job *Job) {
	span := trace.FromContext(ctx)
	if span == nil || job == nil {
		return
	}
	tid, _, _ := job.traceParent()
	span.AddEvent("dlq.retry", map[string]any{trace.AttrJobID: job.ID, trace.AttrJobType: job.Type, "job_trace_id": tid})
}
