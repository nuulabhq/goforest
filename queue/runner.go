package queue

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nuulabhq/goforest/trace"
)

// JobStatus is the lifecycle state of a job as seen by a worker.
type JobStatus string

const (
	// JobStatusPending: the job is waiting in the queue (also used after a
	// failed attempt that will be retried).
	JobStatusPending JobStatus = "pending"
	// JobStatusScheduled: the job is held until its RunAt time.
	JobStatusScheduled JobStatus = "scheduled"
	// JobStatusRunning: a worker is executing the job's handler.
	JobStatusRunning JobStatus = "running"
	// JobStatusCompleted: the handler returned nil.
	JobStatusCompleted JobStatus = "completed"
	// JobStatusFailed: the job ran out of attempts (or had no handler) and
	// was sent to the DLQ.
	JobStatusFailed JobStatus = "failed"
)

// StatusEvent reports a job status change from a Worker, PartitionedWorker
// or BatchProcessor.
type StatusEvent struct {
	// Job is the job the event is about. Treat it as read-only.
	Job *Job
	// Status is the new status. A failed attempt that will be retried is
	// reported as JobStatusPending with Retrying set.
	Status JobStatus
	// Retrying is true when a failed attempt was re-enqueued.
	Retrying bool
	// Attempts is the number of failed attempts so far (Job.Attempts).
	Attempts int
	// Error is the handler error for failed or retried attempts.
	Error string
	// Duration is how long the handler ran (completed, failed, retried).
	Duration time.Duration
	// WorkerID is the ID set with WithDLQ / WithWorkerID, if any.
	WorkerID string
	// Timestamp is when the status changed.
	Timestamp time.Time
}

// EventType maps the status change to the matching EventStore event type:
// job.started, job.completed, job.retried, job.dlq or job.queued.
func (e StatusEvent) EventType() EventType {
	switch e.Status {
	case JobStatusRunning:
		return EventJobStarted
	case JobStatusCompleted:
		return EventJobCompleted
	case JobStatusFailed:
		return EventJobDLQ
	case JobStatusPending:
		if e.Retrying {
			return EventJobRetried
		}
		return EventJobQueued
	case JobStatusScheduled:
		return EventJobQueued
	}
	return EventType("job." + string(e.Status))
}

// StatusListener receives job status changes. It is called synchronously on
// the worker goroutine, so it must not block for long.
type StatusListener func(StatusEvent)

// WorkerStats is a snapshot of a worker's activity counters.
type WorkerStats struct {
	// Workers is the number of processing goroutines currently running.
	Workers int `json:"workers"`
	// Active is the number of jobs currently being processed.
	Active int `json:"active"`
	// Processed is the total number of handler runs that finished
	// (completed + failed attempts, including retried ones).
	Processed int64 `json:"processed"`
	// Completed is the total number of jobs whose handler returned nil.
	Completed int64 `json:"completed"`
	// Failed is the total number of jobs sent to the DLQ (out of attempts
	// or no handler).
	Failed int64 `json:"failed"`
	// Retried is the total number of failed attempts that were re-enqueued.
	Retried int64 `json:"retried"`
	// Completed24h and Failed24h count the same events over the last 24h
	// (one-minute resolution).
	Completed24h int64 `json:"completed_24h"`
	Failed24h    int64 `json:"failed_24h"`
	// Throughput is finished handler runs per second, averaged over the
	// last 60 seconds.
	Throughput float64 `json:"throughput"`
	// StartedAt is when Start was first called (zero if never started).
	StartedAt time.Time `json:"started_at,omitzero"`
}

// windowCounter counts events in per-second buckets (last 60s) and
// per-minute buckets (last 24h).
type windowCounter struct {
	mu       sync.Mutex
	secs     [60]int64
	secStamp [60]int64
	mins     [1440]int64
	minStamp [1440]int64
}

func (c *windowCounter) add(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := now.Unix()
	i := s % 60
	if c.secStamp[i] != s {
		c.secStamp[i] = s
		c.secs[i] = 0
	}
	c.secs[i]++
	m := s / 60
	j := m % 1440
	if c.minStamp[j] != m {
		c.minStamp[j] = m
		c.mins[j] = 0
	}
	c.mins[j]++
}

// lastMinute returns the count over the last 60 seconds.
func (c *windowCounter) lastMinute(now time.Time) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := now.Unix()
	var total int64
	for i := range c.secs {
		if st := c.secStamp[i]; st > s-60 && st <= s {
			total += c.secs[i]
		}
	}
	return total
}

// lastDay returns the count over the last 24 hours.
func (c *windowCounter) lastDay(now time.Time) int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := now.Unix() / 60
	var total int64
	for j := range c.mins {
		if st := c.minStamp[j]; st > m-1440 && st <= m {
			total += c.mins[j]
		}
	}
	return total
}

// jobRunner holds the retry / DLQ / stats / status-event logic shared by
// Worker, PartitionedWorker and BatchProcessor.
type jobRunner struct {
	queue             Queue
	dlq               *DLQ
	workerID          string
	defaultMaxRetries int

	workers   atomic.Int64
	active    atomic.Int64
	processed atomic.Int64
	completed atomic.Int64
	failed    atomic.Int64
	retried   atomic.Int64
	startedAt atomic.Int64 // unix nanos

	finishedWin  windowCounter
	completedWin windowCounter
	failedWin    windowCounter

	listenersMu sync.RWMutex
	listeners   []StatusListener

	now func() time.Time
}

func newJobRunner(q Queue) *jobRunner {
	return &jobRunner{queue: q, now: time.Now}
}

func (r *jobRunner) addListener(fn StatusListener) {
	if fn == nil {
		return
	}
	r.listenersMu.Lock()
	r.listeners = append(r.listeners, fn)
	r.listenersMu.Unlock()
}

func (r *jobRunner) emit(ev StatusEvent) {
	r.listenersMu.RLock()
	ls := r.listeners
	r.listenersMu.RUnlock()
	if len(ls) == 0 {
		return
	}
	ev.WorkerID = r.workerID
	if ev.Timestamp.IsZero() {
		ev.Timestamp = r.now()
	}
	if ev.Job != nil {
		ev.Attempts = ev.Job.Attempts
	}
	for _, fn := range ls {
		fn(ev)
	}
}

func (r *jobRunner) markStarted() {
	r.startedAt.CompareAndSwap(0, r.now().UnixNano())
}

// applyDefaults sets the default MaxRetries on jobs that have none.
func (r *jobRunner) applyDefaults(job *Job) {
	if job.MaxRetries <= 0 && r.defaultMaxRetries > 0 {
		job.MaxRetries = r.defaultMaxRetries
	}
}

// run executes one attempt of job inside a job span (see startJobSpan):
// begin, the handler, then finish (retry / DLQ). extra is key, value pairs
// added to the span's attributes.
func (r *jobRunner) run(ctx context.Context, job *Job, h Handler, extra ...any) {
	r.applyDefaults(job)
	var attrs map[string]any
	if len(extra) > 1 && trace.Enabled(ctx) {
		attrs = make(map[string]any, len(extra)/2)
		for i := 0; i+1 < len(extra); i += 2 {
			if k, ok := extra[i].(string); ok {
				attrs[k] = extra[i+1]
			}
		}
	}
	ctx, span := startJobSpan(ctx, job, r.workerID, attrs)
	start := r.begin(job)
	err := runHandler(ctx, h, job)
	r.finish(ctx, job, err, start)
	span.End(err)
}

// begin marks a job as running.
func (r *jobRunner) begin(job *Job) time.Time {
	r.applyDefaults(job)
	r.active.Add(1)
	start := r.now()
	r.emit(StatusEvent{Job: job, Status: JobStatusRunning, Timestamp: start})
	return start
}

// finish records the outcome of one handler run and retries or dead-letters
// the job on error.
func (r *jobRunner) finish(ctx context.Context, job *Job, err error, start time.Time) {
	defer r.active.Add(-1)
	now := r.now()
	d := now.Sub(start)
	r.processed.Add(1)
	r.finishedWin.add(now)

	if err == nil {
		r.completed.Add(1)
		r.completedWin.add(now)
		r.emit(StatusEvent{Job: job, Status: JobStatusCompleted, Duration: d, Timestamp: now})
		return
	}
	r.fail(ctx, job, err, d, now)
}

// fail increments attempts and either re-enqueues the job or sends it to the DLQ.
func (r *jobRunner) fail(ctx context.Context, job *Job, err error, d time.Duration, now time.Time) {
	job.Attempts++
	if job.Attempts < job.MaxRetries {
		if enqErr := r.queue.Enqueue(ctx, job); enqErr == nil {
			trace.FromContext(ctx).AddEvent("retry", map[string]any{
				trace.AttrAttempt: job.Attempts, trace.AttrMaxRetries: job.MaxRetries, trace.AttrError: err.Error(),
			})
			r.retried.Add(1)
			r.emit(StatusEvent{Job: job, Status: JobStatusPending, Retrying: true, Error: err.Error(), Duration: d, Timestamp: now})
			return
		} else {
			err = fmt.Errorf("%w (re-enqueue failed: %v)", err, enqErr)
		}
	}
	r.deadLetter(ctx, job, err, d, now)
}

// deadLetter sends a job to the DLQ and records the failure.
func (r *jobRunner) deadLetter(ctx context.Context, job *Job, err error, d time.Duration, now time.Time) {
	r.failed.Add(1)
	r.failedWin.add(now)
	if span := trace.FromContext(ctx); span != nil {
		span.SetAttr("dlq", true)
		span.AddEvent("dlq", map[string]any{trace.AttrAttempt: job.Attempts, "reason": err.Error()})
	}
	if r.dlq != nil {
		_ = r.dlq.Add(ctx, job, err, r.workerID)
	} else if mover, ok := r.queue.(DLQMover); ok {
		_ = mover.MoveToDLQ(ctx, job, err.Error())
	}
	r.emit(StatusEvent{Job: job, Status: JobStatusFailed, Error: err.Error(), Duration: d, Timestamp: now})
}

// noHandler dead-letters a job whose type has no registered handler.
func (r *jobRunner) noHandler(ctx context.Context, job *Job) {
	r.applyDefaults(job)
	ctx, span := startJobSpan(ctx, job, r.workerID, nil)
	err := fmt.Errorf("no handler registered for job type %q", job.Type)
	r.deadLetter(ctx, job, err, 0, r.now())
	span.End(err)
}

func (r *jobRunner) stats() WorkerStats {
	now := r.now()
	s := WorkerStats{
		Workers:      int(r.workers.Load()),
		Active:       int(r.active.Load()),
		Processed:    r.processed.Load(),
		Completed:    r.completed.Load(),
		Failed:       r.failed.Load(),
		Retried:      r.retried.Load(),
		Completed24h: r.completedWin.lastDay(now),
		Failed24h:    r.failedWin.lastDay(now),
		Throughput:   float64(r.finishedWin.lastMinute(now)) / 60,
	}
	if ns := r.startedAt.Load(); ns != 0 {
		s.StartedAt = time.Unix(0, ns)
	}
	return s
}
