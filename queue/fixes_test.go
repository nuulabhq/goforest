package queue

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newFakeDragonfly(t *testing.T, cfg Config) (*fakeRedis, *DragonflyQueue) {
	t.Helper()
	f := startFakeRedis(t)
	cfg.Address = f.Addr()
	if cfg.QueueName == "" {
		cfg.QueueName = "test:jobs"
	}
	dq, err := NewDragonflyQueue(cfg)
	if err != nil {
		t.Fatalf("NewDragonflyQueue: %v", err)
	}
	t.Cleanup(func() { dq.Close() })
	return f, dq
}

func waitFor(t *testing.T, d time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", msg)
}

func TestDragonflyQueue_AppliesConfigMaxRetries(t *testing.T) {
	_, dq := newFakeDragonfly(t, Config{MaxRetries: 4})
	ctx := context.Background()

	j, _ := NewJob("t", 1)
	if err := dq.Enqueue(ctx, j); err != nil {
		t.Fatal(err)
	}
	explicit, _ := NewJob("t", 2)
	explicit.WithMaxRetries(1)
	if err := dq.Enqueue(ctx, explicit); err != nil {
		t.Fatal(err)
	}

	got1, err := dq.Dequeue(ctx, time.Second)
	if err != nil || got1 == nil {
		t.Fatalf("dequeue: %v %v", got1, err)
	}
	got2, _ := dq.Dequeue(ctx, time.Second)
	if got1.MaxRetries != 4 {
		t.Fatalf("default MaxRetries not applied: %d", got1.MaxRetries)
	}
	if got2.MaxRetries != 1 {
		t.Fatalf("explicit MaxRetries overridden: %d", got2.MaxRetries)
	}
}

func TestWorker_ConfigMaxRetriesUsedForRetries(t *testing.T) {
	q := NewMemoryQueue(Config{MaxRetries: 3})
	var attempts atomic.Int32
	w := NewWorker(q)
	w.Handle("f", func(ctx context.Context, job *Job) error {
		attempts.Add(1)
		return errors.New("boom")
	})
	j, _ := NewJob("f", 0)
	q.Enqueue(context.Background(), j)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx, 1)
	waitFor(t, 2*time.Second, func() bool { return len(q.DLQJobs()) == 1 }, "job in DLQ")
	if attempts.Load() != 3 {
		t.Fatalf("attempts=%d want 3", attempts.Load())
	}
}

func TestWorker_WithMaxRetriesDefault(t *testing.T) {
	q := NewMemoryQueue(Config{})
	var attempts atomic.Int32
	w := NewWorker(q).WithMaxRetries(2)
	w.Handle("f", func(ctx context.Context, job *Job) error {
		attempts.Add(1)
		return errors.New("boom")
	})
	j, _ := NewJob("f", 0)
	q.Enqueue(context.Background(), j)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx, 1)
	waitFor(t, 2*time.Second, func() bool { return len(q.DLQJobs()) == 1 }, "job in DLQ")
	if attempts.Load() != 2 {
		t.Fatalf("attempts=%d want 2", attempts.Load())
	}
}

func TestWorker_PanicBecomesError(t *testing.T) {
	q := NewMemoryQueue(Config{})
	w := NewWorker(q)
	w.Handle("p", func(ctx context.Context, job *Job) error { panic("kaboom") })
	j, _ := NewJob("p", 0)
	q.Enqueue(context.Background(), j)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx, 1)
	waitFor(t, 2*time.Second, func() bool { return len(q.DLQJobs()) == 1 }, "panicking job in DLQ")
	if r := q.DLQJobs()[0].Metadata["dlq_reason"]; r != "handler panic: kaboom" {
		t.Fatalf("reason=%q", r)
	}
}

func TestBatchProcessor_ExhaustedFailuresGoToDLQ(t *testing.T) {
	q := NewMemoryQueue(Config{})
	bp := NewBatchProcessor(q, nil)
	var calls atomic.Int32
	bp.HandleBatch("b", 2, func(ctx context.Context, jobs []*Job) []error {
		calls.Add(1)
		errs := make([]error, len(jobs))
		for i, j := range jobs {
			var n int
			json.Unmarshal(j.Payload, &n)
			if n == 1 {
				errs[i] = errors.New("bad item")
			}
		}
		return errs
	})
	bp.WithTimeout("b", 20*time.Millisecond)

	var events sync.Map
	bp.OnStatus(func(e StatusEvent) {
		if e.Status == JobStatusFailed {
			events.Store(e.Job.ID, e.Error)
		}
	})

	ok, _ := NewJob("b", 0)
	bad, _ := NewJob("b", 1)
	bad.WithMaxRetries(2)
	q.Enqueue(context.Background(), ok)
	q.Enqueue(context.Background(), bad)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bp.Start(ctx)

	waitFor(t, 3*time.Second, func() bool { return len(q.DLQJobs()) == 1 }, "failed batch job in DLQ")
	d := q.DLQJobs()[0]
	if d.ID != bad.ID || d.Attempts != 2 || d.Metadata["dlq_reason"] != "bad item" {
		t.Fatalf("dlq job=%+v", d)
	}
	if v, ok := events.Load(bad.ID); !ok || v != "bad item" {
		t.Fatalf("failed status event missing: %v", v)
	}
	st := bp.Stats()
	if st.Completed != 1 || st.Failed != 1 || st.Retried != 1 {
		t.Fatalf("stats=%+v", st)
	}
}

func TestBatchProcessor_WithDLQUsesDLQ(t *testing.T) {
	f := startFakeRedis(t)
	client := f.client()
	defer client.Close()
	dlq := NewDLQ(client, "batch")
	q := NewMemoryQueue(Config{})
	bp := NewBatchProcessor(q, nil).WithDLQ(dlq, "bw")
	bp.HandleBatch("b", 1, func(ctx context.Context, jobs []*Job) []error {
		return []error{errors.New("nope")}
	})
	bp.WithTimeout("b", 10*time.Millisecond)
	j, _ := NewJob("b", 1)
	q.Enqueue(context.Background(), j)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	bp.Start(ctx)
	waitFor(t, 2*time.Second, func() bool { n, _ := dlq.Len(context.Background()); return n == 1 }, "entry in DLQ")
	entries, _ := dlq.Get(context.Background(), 0, -1)
	if entries[0].Error != "nope" || entries[0].WorkerID != "bw" {
		t.Fatalf("entry=%+v", entries[0])
	}
}

func TestPartitionedWorker_RetriesAndDeadLetters(t *testing.T) {
	s0 := NewMemoryQueue(Config{})
	s1 := NewMemoryQueue(Config{})
	sq, err := NewShardedQueueFrom([]Queue{s0, s1}, HashShard)
	if err != nil {
		t.Fatal(err)
	}
	j, _ := NewJob("f", 0)
	j.WithMaxRetries(3)
	if err := sq.Enqueue(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	shard := sq.hashShard(j.ID)

	var attempts atomic.Int32
	pw := NewPartitionedWorker(sq, shard)
	pw.Handle("f", func(ctx context.Context, job *Job) error {
		attempts.Add(1)
		return errors.New("fail")
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pw.Start(ctx, 1)

	shardQ := []*MemoryQueue{s0, s1}[shard]
	waitFor(t, 2*time.Second, func() bool { return len(shardQ.DLQJobs()) == 1 }, "partitioned job in DLQ")
	if attempts.Load() != 3 {
		t.Fatalf("attempts=%d want 3", attempts.Load())
	}
	st := pw.Stats()
	if st.Failed != 1 || st.Retried != 2 || st.Workers != 1 {
		t.Fatalf("stats=%+v", st)
	}
	pw.Stop()
	pw.Stop()
}

func TestAdvancedQueue_SchedulerRuns(t *testing.T) {
	f, dq := newFakeDragonfly(t, Config{})
	aq := newAdvancedQueue(dq)
	defer aq.Close()
	j, _ := NewJob("later", 1)
	if err := aq.EnqueueDelayed(context.Background(), j, 300*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if f.zLen(dq.scheduledKey()) != 1 {
		t.Fatal("job not in scheduled set")
	}
	// Nobody calls Dequeue: the scheduler alone must promote it.
	waitFor(t, 3*time.Second, func() bool { return f.listLen(dq.queueKey) == 1 }, "scheduler promoted job")
	if f.zLen(dq.scheduledKey()) != 0 {
		t.Fatal("scheduled set not emptied")
	}
}

func TestDragonflyQueue_DelayedJobs(t *testing.T) {
	_, dq := newFakeDragonfly(t, Config{MaxRetries: 2})
	ctx := context.Background()
	j, _ := NewJob("d", 1)
	start := time.Now()
	if err := EnqueueDelayed(ctx, dq, j, 200*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if n, _ := dq.ScheduledLen(ctx); n != 1 {
		t.Fatalf("ScheduledLen=%d", n)
	}
	if n, _ := dq.Len(ctx); n != 0 {
		t.Fatalf("Len=%d, delayed job must not be ready", n)
	}
	got, err := dq.Dequeue(ctx, 100*time.Millisecond)
	if err != nil || got != nil {
		t.Fatalf("got job too early: %v %v", got, err)
	}
	got, err = dq.Dequeue(ctx, 2*time.Second)
	if err != nil || got == nil {
		t.Fatalf("delayed job not delivered: %v", err)
	}
	if time.Since(start) < 200*time.Millisecond {
		t.Fatal("delivered before delay")
	}
	if got.ID != j.ID || got.RunAt.IsZero() || got.MaxRetries != 2 {
		t.Fatalf("job=%+v", got)
	}

	// A past time enqueues immediately.
	now, _ := NewJob("d", 2)
	if err := EnqueueAt(ctx, dq, now, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, _ := dq.Len(ctx); n != 1 {
		t.Fatalf("Len=%d want 1", n)
	}
}

func TestEnqueueAt_UnsupportedQueue(t *testing.T) {
	var q Queue = struct{ Queue }{NewMemoryQueue(Config{})}
	j, _ := NewJob("x", 0)
	if err := EnqueueDelayed(context.Background(), q, j, time.Hour); !errors.Is(err, ErrDelayNotSupported) {
		t.Fatalf("err=%v", err)
	}
	if err := EnqueueAt(context.Background(), q, j, time.Now()); err != nil {
		t.Fatalf("immediate enqueue failed: %v", err)
	}
}

func TestMemoryQueue_PriorityAndDelay(t *testing.T) {
	q := NewMemoryQueue(Config{})
	ctx := context.Background()
	lo, _ := NewJob("x", "lo")
	hi, _ := NewJob("x", "hi")
	hi.WithPriority(5)
	later, _ := NewJob("x", "later")
	q.Enqueue(ctx, lo)
	q.Enqueue(ctx, hi)
	q.EnqueueDelayed(ctx, later, 100*time.Millisecond)

	if n, _ := q.ScheduledLen(ctx); n != 1 {
		t.Fatalf("ScheduledLen=%d", n)
	}
	a, _ := q.Dequeue(ctx, time.Second)
	b, _ := q.Dequeue(ctx, time.Second)
	if a.ID != hi.ID || b.ID != lo.ID {
		t.Fatal("priority order wrong")
	}
	c, _ := q.Dequeue(ctx, 2*time.Second)
	if c == nil || c.ID != later.ID {
		t.Fatal("delayed job not delivered")
	}
	q.Close()
	if _, err := q.Dequeue(ctx, time.Second); !errors.Is(err, ErrQueueClosed) {
		t.Fatalf("err=%v", err)
	}
}

func TestShardedQueue_EnqueueAt(t *testing.T) {
	s0, s1 := NewMemoryQueue(Config{}), NewMemoryQueue(Config{})
	sq, _ := NewShardedQueueFrom([]Queue{s0, s1}, RoundRobinShard)
	j, _ := NewJob("x", 0)
	if err := EnqueueDelayed(context.Background(), sq, j, time.Hour); err != nil {
		t.Fatal(err)
	}
	if n, _ := sq.ScheduledLen(context.Background()); n != 1 {
		t.Fatalf("ScheduledLen=%d", n)
	}
}

func TestWorker_StatsAndStatusEvents(t *testing.T) {
	q := NewMemoryQueue(Config{})
	w := NewWorker(q).WithWorkerID("w1")
	release := make(chan struct{})
	w.Handle("ok", func(ctx context.Context, job *Job) error {
		<-release
		return nil
	})
	w.Handle("bad", func(ctx context.Context, job *Job) error { return errors.New("x") })

	var mu sync.Mutex
	var seq []string
	w.OnStatus(func(e StatusEvent) {
		mu.Lock()
		defer mu.Unlock()
		tag := e.Job.Type + ":" + string(e.Status)
		if e.Retrying {
			tag += "+retry"
		}
		seq = append(seq, tag)
		if e.WorkerID != "w1" {
			t.Errorf("worker id %q", e.WorkerID)
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx, 2)
	if st := w.Stats(); st.Workers != 2 || st.StartedAt.IsZero() {
		t.Fatalf("stats=%+v", st)
	}

	okJob, _ := NewJob("ok", 0)
	q.Enqueue(ctx, okJob)
	waitFor(t, time.Second, func() bool { return w.Stats().Active == 1 }, "active=1")
	close(release)
	waitFor(t, time.Second, func() bool { return w.Stats().Completed == 1 }, "completed=1")

	badJob, _ := NewJob("bad", 0)
	badJob.WithMaxRetries(2)
	q.Enqueue(ctx, badJob)
	waitFor(t, time.Second, func() bool { return w.Stats().Failed == 1 }, "failed=1")

	st := w.Stats()
	if st.Active != 0 || st.Processed != 3 || st.Retried != 1 || st.Completed24h != 1 || st.Failed24h != 1 {
		t.Fatalf("stats=%+v", st)
	}
	if st.Throughput <= 0 {
		t.Fatalf("throughput=%v", st.Throughput)
	}

	mu.Lock()
	got := append([]string(nil), seq...)
	mu.Unlock()
	want := []string{"ok:running", "ok:completed", "bad:running", "bad:pending+retry", "bad:running", "bad:failed"}
	if len(got) != len(want) {
		t.Fatalf("events=%v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events=%v want %v", got, want)
		}
	}

	cancel()
	waitFor(t, 7*time.Second, func() bool { return w.Stats().Workers == 0 }, "workers exit")
}

func TestStatusEvent_EventType(t *testing.T) {
	cases := map[EventType]StatusEvent{
		EventJobStarted:   {Status: JobStatusRunning},
		EventJobCompleted: {Status: JobStatusCompleted},
		EventJobRetried:   {Status: JobStatusPending, Retrying: true},
		EventJobDLQ:       {Status: JobStatusFailed},
		EventJobQueued:    {Status: JobStatusScheduled},
	}
	for want, ev := range cases {
		if got := ev.EventType(); got != want {
			t.Errorf("%v: got %v want %v", ev.Status, got, want)
		}
	}
}

func TestWindowCounter(t *testing.T) {
	var c windowCounter
	base := time.Unix(1_700_000_000, 0)
	c.add(base)
	c.add(base.Add(30 * time.Second))
	c.add(base.Add(2 * time.Hour))
	now := base.Add(2*time.Hour + 10*time.Second)
	if n := c.lastMinute(now); n != 1 {
		t.Fatalf("lastMinute=%d", n)
	}
	if n := c.lastDay(now); n != 3 {
		t.Fatalf("lastDay=%d", n)
	}
	if n := c.lastDay(base.Add(25 * time.Hour)); n != 1 {
		t.Fatalf("lastDay after 25h=%d", n)
	}
}

func TestEventRecorder_ForwardsDelayAndDLQ(t *testing.T) {
	f := startFakeRedis(t)
	client := f.client()
	defer client.Close()
	store := NewEventStore(client)
	inner := NewMemoryQueue(Config{})
	rec := NewEventRecorder(inner, store, "w")
	var _ DelayedEnqueuer = rec
	var _ DLQMover = rec

	j, _ := NewJob("x", 0)
	if err := EnqueueDelayed(context.Background(), rec, j, time.Hour); err != nil {
		t.Fatal(err)
	}
	if n, _ := rec.ScheduledLen(context.Background()); n != 1 {
		t.Fatalf("ScheduledLen=%d", n)
	}
	if err := rec.MoveToDLQ(context.Background(), j, "boom"); err != nil {
		t.Fatal(err)
	}
	if len(inner.DLQJobs()) != 1 {
		t.Fatal("DLQ not forwarded")
	}
}

func TestListScheduled(t *testing.T) {
	ctx := context.Background()
	_, dq := newFakeDragonfly(t, Config{})
	ef := startFakeRedis(t)
	ec := ef.client()
	defer ec.Close()
	mq := NewMemoryQueue(Config{})
	sq, _ := NewShardedQueueFrom([]Queue{NewMemoryQueue(Config{}), NewMemoryQueue(Config{})}, RoundRobinShard)
	for name, q := range map[string]Queue{"dragonfly": dq, "memory": mq, "sharded": sq, "events": NewEventRecorder(NewMemoryQueue(Config{}), NewEventStore(ec), "w")} {
		t.Run(name, func(t *testing.T) {
			for _, d := range []time.Duration{3 * time.Hour, time.Hour, 2 * time.Hour} {
				j, _ := NewJob("x", int(d/time.Hour))
				if err := EnqueueDelayed(ctx, q, j, d); err != nil {
					t.Fatal(err)
				}
			}
			sl, ok := q.(ScheduledLister)
			if !ok {
				t.Fatal("not a ScheduledLister")
			}
			jobs, err := sl.ListScheduled(ctx, 2)
			if err != nil {
				t.Fatal(err)
			}
			if len(jobs) != 2 || !jobs[0].RunAt.Before(jobs[1].RunAt) || string(jobs[0].Payload) != "1" {
				t.Fatalf("jobs = %+v", jobs)
			}
		})
	}
}
