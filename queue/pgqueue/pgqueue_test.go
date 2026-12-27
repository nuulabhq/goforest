package pgqueue

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/queue"
)

/* ───────────────────────── unit (no database) ───────────────────────── */

func TestSQLBuilding(t *testing.T) {
	s := buildSQL("forest_queue")
	if !strings.Contains(s.claim, "FOR UPDATE SKIP LOCKED") || !strings.Contains(s.claim, `"forest_queue"."jobs"`) ||
		strings.Contains(s.claim, "ANY($5)") || !strings.Contains(s.claimTypes, "type = ANY($5)") {
		t.Fatalf("claim:\n%s", s.claim)
	}
	if !strings.Contains(s.claim, "ORDER BY priority DESC, run_at, seq") || !strings.Contains(s.claim, "attempts = j.attempts + 1") {
		t.Fatal("claim order or attempt count")
	}
	for name, sql := range map[string]string{"heartbeat": s.heartbeat, "complete": s.complete} {
		if !strings.Contains(sql, "lease_id = $2 AND status = 'leased'") {
			t.Errorf("%s is not fenced by the lease:\n%s", name, sql)
		}
	}
	if !strings.Contains(s.reap, "FOR UPDATE SKIP LOCKED") || !strings.Contains(s.reap, "THEN 'dead' ELSE 'queued'") {
		t.Fatalf("reap:\n%s", s.reap)
	}
	all := []string{s.enqueue, s.claim, s.claimTypes, s.heartbeat, s.complete, s.completeReplay, s.lockLeased, s.failRetry,
		s.toDead, s.reap, s.insertDead, s.insertDeadFromJob, s.peek, s.lenDue, s.lenScheduled, s.stats, s.purge,
		s.deadList, s.deadGet, s.deadDelete, s.requeueDead, s.jobGet}
	for _, m := range migrations {
		all = append(all, render("forest_queue", m))
	}
	for _, sql := range all {
		if strings.Contains(sql, "{{") {
			t.Fatalf("unrendered placeholder:\n%s", sql)
		}
	}
	if !strings.Contains(render("forest_queue", migrations[0]), "CHECK ((status = 'leased') = (lease_id IS NOT NULL))") {
		t.Fatal("lease invariant missing")
	}
}

func TestBackoffAndLeases(t *testing.T) {
	for i := 0; i < 200; i++ {
		for att, want := range map[int]time.Duration{0: time.Minute, 1: time.Minute, 2: 5 * time.Minute, 3: 15 * time.Minute, 9: 15 * time.Minute} {
			d := DefaultBackoff(att)
			if d < want*8/10 || d > want*12/10 {
				t.Fatalf("attempt %d: %s outside ±20%% of %s", att, d, want)
			}
		}
		exp := ExponentialBackoff(2*time.Second, 5*time.Minute)
		if d := exp(20); d < 0 || d > 5*time.Minute {
			t.Fatalf("capped backoff %s", d)
		}
		if d := exp(1); d > 2*time.Second {
			t.Fatalf("first backoff %s", d)
		}
	}
	tbl := backoffTable(func(n int) time.Duration { return time.Duration(n) * time.Second }, 4)
	if len(tbl) != 4 || tbl[0] != 1 || tbl[3] != 4 {
		t.Fatal(tbl)
	}
	now := time.Unix(1000, 0)
	if leaseExpired(now, now.Add(-20*time.Second), 30*time.Second) || !leaseExpired(now, now.Add(-31*time.Second), 30*time.Second) ||
		leaseExpired(now, time.Time{}, 0) {
		t.Fatal("leaseExpired")
	}
	if heartbeatEvery(60*time.Second) != 20*time.Second || heartbeatEvery(time.Millisecond) != 100*time.Millisecond {
		t.Fatal("heartbeatEvery")
	}
	if r := []rune(cutError(strings.Repeat("é", 5000))); len(r) != 4096 {
		t.Fatal(len(r))
	}
	if !IsPermanent(Permanent(errors.New("x"))) || IsPermanent(errors.New("x")) || Permanent(nil) != nil {
		t.Fatal("Permanent")
	}
	c := Config{}
	if err := c.defaults(); err != nil || c.Schema != "forest_queue" || c.Queue != "default" || c.LeaseDuration != time.Minute ||
		c.ReapGrace != 30*time.Second || c.MaxAttempts != 3 || c.WorkerID == "" {
		t.Fatalf("%+v %v", c, err)
	}
	c = Config{ReapGrace: -1}
	_ = c.defaults()
	if c.ReapGrace != 0 {
		t.Fatal("negative grace should mean none")
	}
	if err := (&Config{Schema: "Bad-Schema"}).defaults(); err == nil {
		t.Fatal("bad schema accepted")
	}
}

/* ───────────────────────── PostgreSQL (gated) ───────────────────────── */

func testQueue(t *testing.T, cfg Config) *Queue {
	url := os.Getenv("FOREST_TEST_POSTGRES_URL")
	if url == "" {
		t.Skip("set FOREST_TEST_POSTGRES_URL to run the PostgreSQL tests")
	}
	if cfg.Schema == "" {
		cfg.Schema = "forest_qtest_" + newLeaseID()[:12]
	}
	if cfg.PollInterval == 0 {
		cfg.PollInterval = 20 * time.Millisecond
	}
	if cfg.Backoff == nil {
		cfg.Backoff = func(int) time.Duration { return 0 }
	}
	q, err := Open(context.Background(), url, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = q.pool.Exec(context.Background(), `DROP SCHEMA IF EXISTS "`+cfg.Schema+`" CASCADE`)
		q.Close()
	})
	return q
}

func mkJob(t *testing.T, typ string, payload any) *queue.Job {
	j, err := queue.NewJob(typ, payload)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestQueueOrderingAndDelay(t *testing.T) {
	q := testQueue(t, Config{})
	ctx := context.Background()
	low := mkJob(t, "a", 1)
	high := mkJob(t, "a", 2).WithPriority(10)
	low2 := mkJob(t, "b", 3)
	later := mkJob(t, "a", 4)
	for _, j := range []*queue.Job{low, high, low2} {
		if err := q.Enqueue(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	// The ordering assertions make several round trips. On a busy database
	// the delay must not elapse while those assertions are still running.
	if err := queue.EnqueueDelayed(ctx, q, later, time.Hour); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.Len(ctx); n != 3 {
		t.Fatalf("len %d", n)
	}
	if n, _ := q.ScheduledLen(ctx); n != 1 {
		t.Fatalf("scheduled %d", n)
	}
	if js, err := q.ListScheduled(ctx, 10); err != nil || len(js) != 1 || js[0].ID != later.ID || js[0].RunAt.IsZero() {
		t.Fatalf("list scheduled %+v %v", js, err)
	}
	if p, _ := q.Peek(ctx); p == nil || p.ID != high.ID {
		t.Fatalf("peek %+v", p)
	}
	var got []string
	for i := 0; i < 3; i++ {
		j, err := q.Dequeue(ctx, time.Second)
		if err != nil || j == nil {
			t.Fatalf("%v %v", j, err)
		}
		if j.Metadata[MetaLeaseID] == "" || j.Attempts != 0 || j.MaxRetries != 3 {
			t.Fatalf("dequeued %+v", j)
		}
		got = append(got, j.ID)
	}
	if got[0] != high.ID || got[1] != low.ID || got[2] != low2.ID {
		t.Fatal("not priority then FIFO")
	}
	if j, err := q.Dequeue(ctx, 50*time.Millisecond); err != nil || j != nil {
		t.Fatalf("expected no job while delayed: %+v %v", j, err)
	}
	// Reschedule the same ID and verify actual delivery against its deadline.
	due := time.Now().Add(100 * time.Millisecond)
	if err := q.EnqueueAt(ctx, later, due); err != nil {
		t.Fatal(err)
	}
	j, err := q.Dequeue(ctx, 2*time.Second)
	if err != nil || j == nil || j.ID != later.ID {
		t.Fatalf("delayed: %+v %v", j, err)
	}
	if time.Now().Before(due) {
		t.Fatal("a delayed job ran early")
	}
	var v int
	_ = json.Unmarshal(j.Payload, &v)
	if v != 4 {
		t.Fatalf("payload %d", v)
	}
	// Claim by type.
	_ = q.Enqueue(ctx, mkJob(t, "x", 0))
	_ = q.Enqueue(ctx, mkJob(t, "y", 0))
	l, _ := q.Claim(ctx, &ClaimOptions{Types: []string{"y"}})
	if l == nil || l.Job.Type != "y" {
		t.Fatalf("typed claim %+v", l)
	}
}

func TestConcurrentClaimsAreExclusive(t *testing.T) {
	q := testQueue(t, Config{})
	ctx := context.Background()
	const n = 60
	for i := 0; i < n; i++ {
		_ = q.Enqueue(ctx, mkJob(t, "t", i))
	}
	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				l, err := q.Claim(ctx, nil)
				if err != nil {
					t.Error(err)
					return
				}
				if l == nil {
					return
				}
				mu.Lock()
				seen[l.Job.ID]++
				mu.Unlock()
				if err := l.Complete(ctx, json.RawMessage(`{"ok":true}`)); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	if len(seen) != n {
		t.Fatalf("claimed %d of %d", len(seen), n)
	}
	for id, c := range seen {
		if c != 1 {
			t.Fatalf("job %s claimed %d times", id, c)
		}
	}
	st, _ := q.Stats(ctx)
	if st.Succeeded != n || st.Queued != 0 || st.Leased != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestLeasesHeartbeatsAndReaper(t *testing.T) {
	q := testQueue(t, Config{LeaseDuration: 400 * time.Millisecond, ReapGrace: -1})
	ctx := context.Background()
	j := mkJob(t, "t", 1).WithMaxRetries(2)
	_ = q.Enqueue(ctx, j)
	l, err := q.Claim(ctx, nil)
	if err != nil || l == nil {
		t.Fatal(err)
	}
	first := l.ExpiresAt
	time.Sleep(50 * time.Millisecond)
	if err := l.Heartbeat(ctx); err != nil || !l.ExpiresAt.After(first) {
		t.Fatalf("heartbeat %v %v %v", err, first, l.ExpiresAt)
	}
	// Let the lease lapse; the reaper requeues the job (attempt 1 of 2 used).
	time.Sleep(500 * time.Millisecond)
	if st, _ := q.Stats(ctx); st.ExpiredLeases != 1 {
		t.Fatalf("expired %+v", st)
	}
	re, dead, err := q.Reap(ctx)
	if err != nil || re != 1 || dead != 0 {
		t.Fatalf("reap %d %d %v", re, dead, err)
	}
	// The old holder is fenced out.
	if err := l.Heartbeat(ctx); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("heartbeat after reap: %v", err)
	}
	if err := l.Complete(ctx, nil); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("complete after reap: %v", err)
	}
	if err := l.Fail(ctx, errors.New("x"), true); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("fail after reap: %v", err)
	}
	info, _ := q.Get(ctx, j.ID)
	if info.Status != StatusQueued || !strings.Contains(info.LastError, "lease expired") {
		t.Fatalf("%+v", info)
	}
	// Second claim, lapses again: attempts spent, dead-lettered.
	l2, _ := q.Claim(ctx, nil)
	if l2 == nil || l2.Job.Attempts != 1 {
		t.Fatalf("second claim %+v", l2)
	}
	time.Sleep(500 * time.Millisecond)
	if _, dead, _ := q.Reap(ctx); dead != 1 {
		t.Fatalf("dead %d", dead)
	}
	dj, _ := q.DeadJobs(ctx, 10)
	if len(dj) != 1 || dj[0].ID != j.ID || dj[0].Attempts != 2 || dj[0].Worker != "reaper" {
		t.Fatalf("%+v", dj)
	}
	// A person retries the dead job.
	if err := q.RetryDead(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	l3, _ := q.Claim(ctx, nil)
	if l3 == nil || l3.Job.Attempts != 0 {
		t.Fatalf("after retry %+v", l3)
	}
	if err := l3.Complete(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := l3.Complete(ctx, nil); err != nil {
		t.Fatalf("idempotent replay: %v", err)
	}
	if dj, _ := q.DeadJobs(ctx, 10); len(dj) != 0 {
		t.Fatalf("dead row left: %+v", dj)
	}
}

func TestRetriesAndDeadLetters(t *testing.T) {
	var waits []int
	var mu sync.Mutex
	q := testQueue(t, Config{Backoff: func(n int) time.Duration {
		mu.Lock()
		waits = append(waits, n)
		mu.Unlock()
		return 0
	}})
	ctx := context.Background()
	j := mkJob(t, "t", 1).WithMaxRetries(3)
	_ = q.Enqueue(ctx, j)
	for i := 0; i < 3; i++ {
		l, _ := q.Claim(ctx, nil)
		if l == nil || l.Job.Attempts != i {
			t.Fatalf("attempt %d: %+v", i, l)
		}
		if err := l.Fail(ctx, errors.New("boom"), true); err != nil {
			t.Fatal(err)
		}
	}
	info, _ := q.Get(ctx, j.ID)
	if info.Status != StatusDead || info.LastError != "boom" {
		t.Fatalf("%+v", info)
	}
	if len(waits) != 2 || waits[0] != 1 || waits[1] != 2 {
		t.Fatalf("backoff called with %v", waits)
	}
	// Permanent failure: dead at once.
	p := mkJob(t, "t", 2)
	_ = q.Enqueue(ctx, p)
	l, _ := q.Claim(ctx, nil)
	_ = l.Fail(ctx, errors.New("bad payload"), false)
	if info, _ := q.Get(ctx, p.ID); info.Status != StatusDead || !strings.HasPrefix(info.LastError, "permanent:") {
		t.Fatalf("%+v", info)
	}
	if st, _ := q.Stats(ctx); st.Dead != 2 {
		t.Fatalf("%+v", st)
	}
	// A retry waits for its backoff.
	slow := testQueue(t, Config{Backoff: func(int) time.Duration { return time.Hour }})
	_ = slow.Enqueue(ctx, mkJob(t, "t", 3))
	l, _ = slow.Claim(ctx, nil)
	_ = l.Fail(ctx, errors.New("later"), true)
	if n, _ := slow.ScheduledLen(ctx); n != 1 {
		t.Fatalf("scheduled %d", n)
	}
	if l, _ := slow.Claim(ctx, nil); l != nil {
		t.Fatal("retried before its backoff")
	}
}

func TestIdempotencyKeys(t *testing.T) {
	q := testQueue(t, Config{})
	ctx := context.Background()
	a := mkJob(t, "sync_github", 1)
	created, err := q.EnqueueUnique(ctx, a, "sync_github:812:github")
	if err != nil || !created {
		t.Fatalf("%v %v", created, err)
	}
	b := mkJob(t, "sync_github", 1)
	created, err = q.EnqueueUnique(ctx, b, "sync_github:812:github")
	if err != nil || created || b.ID != a.ID {
		t.Fatalf("duplicate: %v %v %s %s", created, err, b.ID, a.ID)
	}
	// Plain Enqueue with the key in metadata behaves the same.
	c := mkJob(t, "sync_github", 1).WithMetadata(MetaIdempotencyKey, "sync_github:812:github")
	if err := q.Enqueue(ctx, c); err != nil || c.ID != a.ID {
		t.Fatalf("%v %s", err, c.ID)
	}
	if n, _ := q.Len(ctx); n != 1 {
		t.Fatalf("len %d", n)
	}
	// Another queue on the same tables has its own keys.
	other := testQueue(t, Config{Schema: q.cfg.Schema, Queue: "other"})
	if created, _ := other.EnqueueUnique(ctx, mkJob(t, "sync_github", 1), "sync_github:812:github"); !created {
		t.Fatal("key leaked across queues")
	}
	// After success and purge, the key is free again.
	l, _ := q.Claim(ctx, nil)
	_ = l.Complete(ctx, nil)
	if n, _ := q.PurgeSucceeded(ctx, -time.Second); n != 1 {
		t.Fatalf("purged %d", n)
	}
	if created, _ := q.EnqueueUnique(ctx, mkJob(t, "sync_github", 1), "sync_github:812:github"); !created {
		t.Fatal("key not freed")
	}
}

func TestProcess(t *testing.T) {
	q := testQueue(t, Config{LeaseDuration: 300 * time.Millisecond, ReapGrace: -1})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls sync.Map
	var done atomic.Int32
	h := func(ctx context.Context, j *queue.Job) error {
		var kind string
		_ = j.UnmarshalPayload(&kind)
		n, _ := calls.LoadOrStore(j.ID, new(atomic.Int32))
		c := n.(*atomic.Int32).Add(1)
		switch kind {
		case "flaky":
			if c == 1 {
				return errors.New("first try fails")
			}
		case "bad":
			return Permanent(errors.New("never"))
		case "panic":
			panic("boom")
		case "slow":
			// Outlives several lease durations; heartbeats keep it.
			select {
			case <-time.After(1200 * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		done.Add(1)
		return nil
	}
	jobs := map[string]*queue.Job{}
	for _, k := range []string{"ok", "flaky", "bad", "panic", "slow"} {
		j := mkJob(t, "work", k).WithMaxRetries(2)
		jobs[k] = j
		_ = q.Enqueue(ctx, j)
	}
	var errs []error
	var emu sync.Mutex
	go q.Process(ctx, h, ProcessOptions{Concurrency: 3, ReapInterval: 100 * time.Millisecond, OnError: func(err error) {
		emu.Lock()
		errs = append(errs, err)
		emu.Unlock()
	}})
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, _ := q.Stats(context.Background())
		if st.Succeeded == 3 && st.Dead == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("stats %+v", st)
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	slowCalls, _ := calls.Load(jobs["slow"].ID)
	if slowCalls.(*atomic.Int32).Load() != 1 {
		t.Fatal("the slow job lost its lease and ran twice")
	}
	if info, _ := q.Get(context.Background(), jobs["panic"].ID); info.Status != StatusDead || !strings.Contains(info.LastError, "handler panic") {
		t.Fatalf("panic job %+v", info)
	}
	emu.Lock()
	defer emu.Unlock()
	if len(errs) != 0 {
		t.Fatalf("process errors %v", errs)
	}
}

// TestWithQueueWorker runs pkg/queue's own Worker on the Postgres queue.
func TestWithQueueWorker(t *testing.T) {
	q := testQueue(t, Config{LeaseDuration: 300 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var ran atomic.Int32
	w := queue.NewWorker(q).OnStatus(q.StatusListener())
	w.Handle("ok", func(ctx context.Context, j *queue.Job) error {
		time.Sleep(500 * time.Millisecond) // longer than the lease: the listener heartbeats
		ran.Add(1)
		return nil
	})
	w.Handle("fail", func(ctx context.Context, j *queue.Job) error { return errors.New("always") })
	okJob := mkJob(t, "ok", 1)
	failJob := mkJob(t, "fail", 1).WithMaxRetries(2)
	_ = q.Enqueue(ctx, okJob)
	_ = q.Enqueue(ctx, failJob)
	w.Start(ctx, 2)
	defer w.Stop()
	deadline := time.Now().Add(10 * time.Second)
	for {
		a, _ := q.Get(context.Background(), okJob.ID)
		b, _ := q.Get(context.Background(), failJob.ID)
		if a.Status == StatusSucceeded && b.Status == StatusDead {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("ok=%s fail=%s", a.Status, b.Status)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, dead, _ := q.Reap(context.Background()); dead != 0 {
		t.Fatal("reaper found work")
	}
	if ran.Load() != 1 {
		t.Fatalf("ok ran %d times", ran.Load())
	}
	dj, _ := q.DeadJobs(context.Background(), 10)
	if len(dj) != 1 || dj[0].ID != failJob.ID || !strings.Contains(dj[0].Reason, "always") {
		t.Fatalf("%+v", dj)
	}
	// RetryDead on a job the worker moved there.
	if err := q.RetryDead(context.Background(), failJob.ID); err != nil {
		t.Fatal(err)
	}
}
