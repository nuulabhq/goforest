package queue

import (
	"container/heap"
	"context"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"time"
)

// ErrQueueClosed is returned by MemoryQueue operations after Close.
var ErrQueueClosed = errors.New("queue: closed")

// MemoryQueue is an in-process Queue for tests, development and single-node
// deployments without Redis. It supports priorities (higher first, FIFO
// within a priority), delayed jobs (DelayedEnqueuer), ScheduledLen and
// MoveToDLQ. Jobs are copied on Enqueue, so callers may keep mutating theirs.
type MemoryQueue struct {
	cfg     Config
	mu      sync.Mutex
	ready   jobHeap
	delayed []*Job
	dlq     []*Job
	seq     uint64
	notify  chan struct{}
	closed  bool
}

// NewMemoryQueue creates an in-memory queue. Only cfg.MaxRetries is used
// (applied on Enqueue to jobs with no MaxRetries).
func NewMemoryQueue(cfg Config) *MemoryQueue {
	return &MemoryQueue{cfg: cfg, notify: make(chan struct{})}
}

type heapItem struct {
	job *Job
	seq uint64
}

type jobHeap []heapItem

func (h jobHeap) Len() int { return len(h) }
func (h jobHeap) Less(i, j int) bool {
	if h[i].job.Priority != h[j].job.Priority {
		return h[i].job.Priority > h[j].job.Priority
	}
	return h[i].seq < h[j].seq
}
func (h jobHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *jobHeap) Push(x any)   { *h = append(*h, x.(heapItem)) }
func (h *jobHeap) Pop() any {
	old := *h
	it := old[len(old)-1]
	*h = old[:len(old)-1]
	return it
}

func cloneJob(job *Job) *Job {
	job.mu.Lock()
	defer job.mu.Unlock()
	c := &Job{
		ID:         job.ID,
		Type:       job.Type,
		Payload:    append(json.RawMessage(nil), job.Payload...),
		Priority:   job.Priority,
		CreatedAt:  job.CreatedAt,
		Attempts:   job.Attempts,
		MaxRetries: job.MaxRetries,
		RunAt:      job.RunAt,
	}
	if job.Metadata != nil {
		c.Metadata = make(map[string]string, len(job.Metadata))
		for k, v := range job.Metadata {
			c.Metadata[k] = v
		}
	}
	return c
}

// wake must be called with mu held.
func (q *MemoryQueue) wake() {
	close(q.notify)
	q.notify = make(chan struct{})
}

// Enqueue adds a job to the ready queue.
func (q *MemoryQueue) Enqueue(ctx context.Context, job *Job) (err error) {
	endSpan := traceEnqueue(ctx, job, q.cfg.QueueName, time.Time{})
	defer func() { endSpan(err) }()
	applyConfigDefaults(q.cfg, job)
	c := cloneJob(job)
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return ErrQueueClosed
	}
	q.seq++
	heap.Push(&q.ready, heapItem{job: c, seq: q.seq})
	q.wake()
	return nil
}

// EnqueueAt holds job until at (see DelayedEnqueuer).
func (q *MemoryQueue) EnqueueAt(ctx context.Context, job *Job, at time.Time) (err error) {
	if !at.After(time.Now()) {
		return q.Enqueue(ctx, job)
	}
	endSpan := traceEnqueue(ctx, job, q.cfg.QueueName, at)
	defer func() { endSpan(err) }()
	applyConfigDefaults(q.cfg, job)
	job.RunAt = at
	c := cloneJob(job)
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return ErrQueueClosed
	}
	q.delayed = append(q.delayed, c)
	q.wake()
	return nil
}

// EnqueueDelayed is EnqueueAt(ctx, job, time.Now().Add(delay)).
func (q *MemoryQueue) EnqueueDelayed(ctx context.Context, job *Job, delay time.Duration) error {
	return q.EnqueueAt(ctx, job, time.Now().Add(delay))
}

// promoteLocked moves due delayed jobs to the ready heap and returns the
// earliest pending RunAt (zero if none). mu must be held.
func (q *MemoryQueue) promoteLocked(now time.Time) time.Time {
	var next time.Time
	kept := q.delayed[:0]
	for _, j := range q.delayed {
		if !j.RunAt.After(now) {
			q.seq++
			heap.Push(&q.ready, heapItem{job: j, seq: q.seq})
			continue
		}
		if next.IsZero() || j.RunAt.Before(next) {
			next = j.RunAt
		}
		kept = append(kept, j)
	}
	for i := len(kept); i < len(q.delayed); i++ {
		q.delayed[i] = nil
	}
	q.delayed = kept
	return next
}

// Dequeue returns the next ready job, waiting up to timeout. It returns
// (nil, nil) on timeout.
func (q *MemoryQueue) Dequeue(ctx context.Context, timeout time.Duration) (*Job, error) {
	deadline := time.Now().Add(timeout)
	for {
		q.mu.Lock()
		if q.closed {
			q.mu.Unlock()
			return nil, ErrQueueClosed
		}
		next := q.promoteLocked(time.Now())
		if q.ready.Len() > 0 {
			it := heap.Pop(&q.ready).(heapItem)
			q.mu.Unlock()
			return it.job, nil
		}
		notify := q.notify
		q.mu.Unlock()

		wait := time.Until(deadline)
		if wait <= 0 {
			return nil, nil
		}
		if !next.IsZero() {
			if d := time.Until(next); d < wait {
				wait = d
			}
		}
		if wait < time.Millisecond {
			wait = time.Millisecond
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-notify:
			t.Stop()
		case <-t.C:
		}
	}
}

// Peek returns the next ready job without removing it.
func (q *MemoryQueue) Peek(ctx context.Context) (*Job, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.promoteLocked(time.Now())
	if q.ready.Len() == 0 {
		return nil, nil
	}
	return q.ready[0].job, nil
}

// Len returns the number of ready jobs (delayed jobs not yet due are not
// counted; see ScheduledLen).
func (q *MemoryQueue) Len(ctx context.Context) (int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.promoteLocked(time.Now())
	return int64(q.ready.Len()), nil
}

// ScheduledLen returns the number of delayed jobs not yet due.
func (q *MemoryQueue) ScheduledLen(ctx context.Context) (int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.promoteLocked(time.Now())
	return int64(len(q.delayed)), nil
}

// ListScheduled returns copies of up to limit delayed jobs, soonest first.
func (q *MemoryQueue) ListScheduled(ctx context.Context, limit int) ([]*Job, error) {
	if limit <= 0 {
		limit = 100
	}
	q.mu.Lock()
	q.promoteLocked(time.Now())
	out := make([]*Job, 0, len(q.delayed))
	for _, j := range q.delayed {
		out = append(out, cloneJob(j))
	}
	q.mu.Unlock()
	sort.SliceStable(out, func(i, k int) bool { return out[i].RunAt.Before(out[k].RunAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// MoveToDLQ stores a failed job in the queue's in-memory dead-letter list.
func (q *MemoryQueue) MoveToDLQ(ctx context.Context, job *Job, reason string) error {
	job.WithMetadata("dlq_reason", reason)
	job.WithMetadata("dlq_time", time.Now().Format(time.RFC3339))
	c := cloneJob(job)
	q.mu.Lock()
	defer q.mu.Unlock()
	q.dlq = append(q.dlq, c)
	return nil
}

// DLQJobs returns a copy of the jobs moved to the dead-letter list.
func (q *MemoryQueue) DLQJobs() []*Job {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]*Job(nil), q.dlq...)
}

// Close wakes blocked Dequeue calls; later operations return ErrQueueClosed.
func (q *MemoryQueue) Close() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.closed {
		q.closed = true
		q.wake()
	}
	return nil
}
