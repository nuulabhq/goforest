package queue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/trace"
)

func waitSpans(t *testing.T, store *trace.MemoryStore, traceID string, want func([]trace.SpanData) bool) []trace.SpanData {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if spans, ok := store.Trace(traceID); ok && want(spans) {
			return spans
		}
		time.Sleep(5 * time.Millisecond)
	}
	spans, _ := store.Trace(traceID)
	t.Fatalf("trace %s never reached the expected shape: %+v", traceID, spans)
	return nil
}

func byKindName(spans []trace.SpanData, kind trace.Kind, name string) []trace.SpanData {
	var out []trace.SpanData
	for _, s := range spans {
		if s.Kind == kind && (name == "" || s.Name == name) && s.Status != trace.StatusRunning {
			out = append(out, s)
		}
	}
	return out
}

func TestTrace_EnqueueToWorker(t *testing.T) {
	store := trace.NewMemoryStore(50)
	base := trace.WithRecorder(context.Background(), store)
	q := NewMemoryQueue(Config{QueueName: "jobs", MaxRetries: 1})

	w := NewWorker(q).WithWorkerID("w1")
	w.Handle("email", func(ctx context.Context, job *Job) error {
		_, s := trace.Start(ctx, trace.KindTool, "smtp.send")
		s.End(nil)
		return nil
	})
	ctx, cancel := context.WithCancel(base)
	defer cancel()
	w.Start(ctx, 1)
	defer w.Stop()

	reqCtx, req := trace.Start(base, trace.KindHTTP, "POST /api/queue/enqueue")
	job, _ := NewJob("email", map[string]string{"to": "a@b.c"})
	if err := q.Enqueue(reqCtx, job); err != nil {
		t.Fatal(err)
	}
	req.End(nil)
	if job.Metadata[trace.TraceParentKey] == "" {
		t.Fatal("trace ids not stored on the job")
	}

	spans := waitSpans(t, store, req.TraceID, func(s []trace.SpanData) bool { return len(byKindName(s, trace.KindTool, "")) == 1 })
	enq := byKindName(spans, trace.KindInternal, "enqueue email")
	jobs := byKindName(spans, trace.KindJob, "email")
	tool := byKindName(spans, trace.KindTool, "smtp.send")
	if len(enq) != 1 || len(jobs) != 1 || len(tool) != 1 {
		t.Fatalf("shape = %+v", spans)
	}
	if enq[0].ParentID != req.SpanID || jobs[0].ParentID != enq[0].SpanID || tool[0].ParentID != jobs[0].SpanID {
		t.Fatal("http → enqueue → job → tool links broken")
	}
	a := jobs[0].Attrs
	if a[trace.AttrJobID] != job.ID || a[trace.AttrJobType] != "email" || a[trace.AttrAttempt] != 1 || a[trace.AttrWorkerID] != "w1" ||
		jobs[0].Input != `{"to":"a@b.c"}` || enq[0].Attrs["queue"] != "jobs" {
		t.Fatalf("job attrs = %+v / %+v", a, enq[0].Attrs)
	}
}

func TestTrace_RetriesAndDLQ(t *testing.T) {
	store := trace.NewMemoryStore(50)
	base := trace.WithRecorder(context.Background(), store)
	q := NewMemoryQueue(Config{MaxRetries: 2})
	w := NewWorker(q)
	w.Handle("flaky", func(ctx context.Context, job *Job) error { return errors.New("boom") })
	ctx, cancel := context.WithCancel(base)
	defer cancel()
	w.Start(ctx, 1)
	defer w.Stop()

	rctx, root := trace.Start(base, trace.KindWorkflow, "caller")
	job, _ := NewJob("flaky", 1)
	_ = q.Enqueue(rctx, job)
	_ = q.Enqueue(rctx, &Job{ID: "orphan", Type: "unknown"})
	root.End(nil)

	spans := waitSpans(t, store, root.TraceID, func(s []trace.SpanData) bool {
		return len(byKindName(s, trace.KindJob, "flaky")) == 2 && len(byKindName(s, trace.KindJob, "unknown")) == 1
	})
	attempts := byKindName(spans, trace.KindJob, "flaky")
	enq := byKindName(spans, trace.KindInternal, "enqueue flaky")
	if len(enq) != 1 {
		t.Fatalf("a retry must not create a new enqueue span: %+v", enq)
	}
	for _, a := range attempts {
		if a.ParentID != enq[0].SpanID || a.Status != trace.StatusError {
			t.Fatalf("attempt = %+v", a)
		}
	}
	first, second := attempts[0], attempts[1]
	if first.Attrs[trace.AttrAttempt] != 1 || second.Attrs[trace.AttrAttempt] != 2 {
		t.Fatal("attempt numbers wrong")
	}
	if len(first.Events) != 1 || first.Events[0].Name != "retry" || second.Attrs["dlq"] != true || second.Events[0].Name != "dlq" {
		t.Fatalf("events: %+v / %+v", first.Events, second.Events)
	}
	nh := byKindName(spans, trace.KindJob, "unknown")[0]
	if nh.Status != trace.StatusError || nh.Attrs["dlq"] != true {
		t.Fatalf("no-handler span = %+v", nh)
	}
}

func TestTrace_PartitionedAndBatch(t *testing.T) {
	store := trace.NewMemoryStore(50)
	base := trace.WithRecorder(context.Background(), store)
	ctx, cancel := context.WithCancel(base)
	defer cancel()

	// Partitioned worker: shard attribute.
	s0, s1 := NewMemoryQueue(Config{}), NewMemoryQueue(Config{})
	sq, _ := NewShardedQueueFrom([]Queue{s0, s1}, RoundRobinShard)
	pw0, pw1 := NewPartitionedWorker(sq, 0), NewPartitionedWorker(sq, 1)
	for _, pw := range []*PartitionedWorker{pw0, pw1} {
		pw.Handle("p", func(context.Context, *Job) error { return nil })
		pw.Start(ctx, 1)
		defer pw.Stop()
	}
	pctx, proot := trace.Start(base, trace.KindHTTP, "req")
	_ = sq.Enqueue(pctx, &Job{ID: "p1", Type: "p"})
	proot.End(nil)
	spans := waitSpans(t, store, proot.TraceID, func(s []trace.SpanData) bool { return len(byKindName(s, trace.KindJob, "p")) == 1 })
	if _, ok := byKindName(spans, trace.KindJob, "p")[0].Attrs["shard"]; !ok {
		t.Fatal("shard attribute missing")
	}

	// Batch processor: one batch span; each job span stays in its own trace.
	bq := NewMemoryQueue(Config{MaxRetries: 1})
	bp := NewBatchProcessor(bq, nil)
	bp.HandleBatch("b", 2, func(ctx context.Context, jobs []*Job) []error {
		return []error{nil, errors.New("second failed")}
	})
	bp.WithTimeout("b", time.Second)
	bp.Start(ctx)

	actx, a := trace.Start(base, trace.KindHTTP, "a")
	_ = bq.Enqueue(actx, &Job{ID: "b1", Type: "b"})
	a.End(nil)
	_ = bq.Enqueue(context.Background(), &Job{ID: "b2", Type: "b"}) // untraced: nests under the batch span

	aSpans := waitSpans(t, store, a.TraceID, func(s []trace.SpanData) bool { return len(byKindName(s, trace.KindJob, "b")) == 1 })
	j1 := byKindName(aSpans, trace.KindJob, "b")[0]
	btid, _ := j1.Attrs["batch_trace_id"].(string)
	if btid == "" || btid == a.TraceID {
		t.Fatalf("job span not linked to its batch: %+v", j1.Attrs)
	}
	bSpans := waitSpans(t, store, btid, func(s []trace.SpanData) bool { return len(byKindName(s, trace.KindJob, "")) == 2 })
	batch := byKindName(bSpans, trace.KindJob, "batch b")
	j2 := byKindName(bSpans, trace.KindJob, "b")
	if len(batch) != 1 || len(j2) != 1 || j2[0].ParentID != batch[0].SpanID || batch[0].Attrs["batch_size"] != 2 ||
		batch[0].Status != trace.StatusError || j2[0].Attrs["dlq"] != true {
		t.Fatalf("batch trace = %+v", bSpans)
	}
}

func TestTrace_OffByDefault(t *testing.T) {
	trace.SetRecorder(nil)
	q := NewMemoryQueue(Config{})
	job := &Job{ID: "x", Type: "t"}
	_ = q.Enqueue(context.Background(), job)
	if len(job.Metadata) != 0 {
		t.Fatal("metadata touched without tracing")
	}
}
