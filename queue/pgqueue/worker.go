package pgqueue

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/queue"
	"github.com/nuulabhq/goforest/trace"
)

// permanentError marks a handler error that must not be retried.
type permanentError struct{ err error }

func (p permanentError) Error() string { return p.err.Error() }
func (p permanentError) Unwrap() error { return p.err }

// Permanent wraps err so Process dead-letters the job at once instead of
// retrying it.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err}
}

// IsPermanent reports whether err was wrapped with Permanent.
func IsPermanent(err error) bool {
	var p permanentError
	return errors.As(err, &p)
}

// ProcessOptions tune Process.
type ProcessOptions struct {
	Concurrency  int           // default 1
	Types        []string      // only these job types
	ReapInterval time.Duration // default 10 s; negative disables the reaper
	// OnError receives errors from claims, heartbeats and completions (not
	// handler errors, which become retries).
	OnError func(error)
}

// Process runs h on claimed jobs until ctx is done: each job is held with
// heartbeats (a lost lease cancels the handler's context and its result is
// discarded), completed on nil, retried with backoff on an error, and
// dead-lettered on Permanent(err) or when its attempts are spent. A panic in
// h is a failed attempt. The reaper runs alongside. Process returns ctx's
// error after every running handler has returned.
func (q *Queue) Process(ctx context.Context, h queue.Handler, opts ProcessOptions) error {
	if opts.Concurrency <= 0 {
		opts.Concurrency = 1
	}
	if opts.ReapInterval == 0 {
		opts.ReapInterval = 10 * time.Second
	}
	report := func(err error) {
		if opts.OnError != nil && err != nil && !errors.Is(err, context.Canceled) {
			opts.OnError(err)
		}
	}
	var wg sync.WaitGroup
	if opts.ReapInterval > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			t := time.NewTicker(opts.ReapInterval)
			defer t.Stop()
			for {
				if _, _, err := q.Reap(ctx); err != nil {
					report(fmt.Errorf("pgqueue reap: %w", err))
				}
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		}()
	}
	claim := &ClaimOptions{Types: opts.Types}
	for i := 0; i < opts.Concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil && !q.closed.Load() {
				wake := q.waitChan()
				l, err := q.Claim(ctx, claim)
				if err != nil {
					report(err)
				}
				if l == nil {
					select {
					case <-ctx.Done():
						return
					case <-wake:
					case <-time.After(q.cfg.PollInterval):
					}
					continue
				}
				report(q.run(ctx, l, h))
			}
		}()
	}
	wg.Wait()
	return ctx.Err()
}

// run executes one leased attempt.
func (q *Queue) run(ctx context.Context, l *Lease, h queue.Handler) error {
	jobCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	// Trace: continue the trace stored on the job at enqueue.
	var span *trace.Span
	if trace.Enabled(ctx) {
		opts := []trace.Option{trace.WithAttrs(map[string]any{
			trace.AttrJobID: l.Job.ID, trace.AttrJobType: l.Job.Type,
			trace.AttrAttempt: l.Job.Attempts + 1, trace.AttrMaxRetries: l.Job.MaxRetries,
			trace.AttrWorkerID: q.cfg.WorkerID, "queue": q.cfg.Queue,
		})}
		if tid, sid, ok := trace.Extract(l.Job.Metadata); ok {
			opts = append(opts, trace.WithParent(tid, sid))
		}
		jobCtx, span = trace.Start(jobCtx, trace.KindJob, l.Job.Type, opts...)
	}

	// Heartbeats.
	beatDone := make(chan struct{})
	go func() {
		defer close(beatDone)
		t := time.NewTicker(heartbeatEvery(q.cfg.LeaseDuration))
		defer t.Stop()
		for {
			select {
			case <-jobCtx.Done():
				return
			case <-t.C:
				if err := l.Heartbeat(ctx); errors.Is(err, ErrLeaseLost) {
					cancel(ErrLeaseLost)
					return
				}
			}
		}
	}()

	err := safeRun(jobCtx, h, l.Job)
	lost := errors.Is(context.Cause(jobCtx), ErrLeaseLost)
	cancel(nil)
	<-beatDone

	switch {
	case lost:
		span.End(ErrLeaseLost)
		return fmt.Errorf("pgqueue: job %s: %w", l.Job.ID, ErrLeaseLost)
	case err == nil:
		span.End(nil)
		return l.Complete(ctx, nil)
	default:
		span.End(err)
		if ferr := l.Fail(ctx, err, !IsPermanent(err)); ferr != nil {
			return ferr
		}
		return nil
	}
}

func safeRun(ctx context.Context, h queue.Handler, job *queue.Job) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("handler panic: %v", p)
		}
	}()
	return h(ctx, job)
}

/* ───────────────────────── queue.Worker integration ───────────────────────── */

// StatusListener returns a queue.StatusListener for queue.Worker.OnStatus:
// while a dequeued job runs it renews the job's lease, and when the handler
// succeeds it marks the job succeeded. (Retries reach the queue through
// Enqueue and dead letters through MoveToDLQ, as the Worker already does.)
//
//	w := queue.NewWorker(q).OnStatus(q.StatusListener())
func (q *Queue) StatusListener() queue.StatusListener {
	return func(ev queue.StatusEvent) {
		if ev.Job == nil {
			return
		}
		leaseID := ev.Job.Metadata[MetaLeaseID]
		switch ev.Status {
		case queue.JobStatusRunning:
			if leaseID != "" {
				q.startBeat(ev.Job.ID, leaseID)
			}
		case queue.JobStatusCompleted:
			q.stopBeat(ev.Job.ID)
			if leaseID != "" {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				_ = q.Complete(ctx, ev.Job.ID, leaseID, nil)
				cancel()
			}
		default:
			q.stopBeat(ev.Job.ID)
		}
	}
}

func (q *Queue) startBeat(jobID, leaseID string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed.Load() {
		return
	}
	if cancel, ok := q.beats[jobID]; ok {
		cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	q.beats[jobID] = cancel
	go func() {
		t := time.NewTicker(heartbeatEvery(q.cfg.LeaseDuration))
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if _, err := q.Heartbeat(ctx, jobID, leaseID); errors.Is(err, ErrLeaseLost) {
					return
				}
			}
		}
	}()
}

func (q *Queue) stopBeat(jobID string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if cancel, ok := q.beats[jobID]; ok {
		cancel()
		delete(q.beats, jobID)
	}
}
