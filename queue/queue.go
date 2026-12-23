// Package queue provides job/task queue capabilities using DragonflyDB/Redis.
// Supports both simple FIFO queues and priority queues for async processing.
package queue

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Queue defines the interface for job queue operations.
type Queue interface {
	// Enqueue adds a job to the queue.
	Enqueue(ctx context.Context, job *Job) error

	// Dequeue retrieves and removes the next job from the queue.
	// Blocks up to timeout duration waiting for a job.
	Dequeue(ctx context.Context, timeout time.Duration) (*Job, error)

	// Peek returns the next job without removing it.
	Peek(ctx context.Context) (*Job, error)

	// Len returns the number of jobs in the queue.
	Len(ctx context.Context) (int64, error)

	// Close closes the queue connection.
	Close() error
}

// Job represents a unit of work in the queue.
// It is safe for concurrent use when using the fluent API methods.
type Job struct {
	// ID is a unique identifier for the job (UUID format).
	ID string `json:"id"`
	// Type identifies the kind of job for routing.
	Type string `json:"type"`
	// Payload contains the job data.
	Payload json.RawMessage `json:"payload"`
	// Priority determines processing order (higher = sooner).
	Priority int `json:"priority,omitempty"`
	// CreatedAt is when the job was created.
	CreatedAt time.Time `json:"created_at"`
	// Attempts tracks retry count.
	Attempts int `json:"attempts,omitempty"`
	// MaxRetries is the maximum number of retry attempts.
	MaxRetries int `json:"max_retries,omitempty"`
	// Metadata holds optional key-value data.
	Metadata map[string]string `json:"metadata,omitempty"`
	// RunAt is set on jobs enqueued with EnqueueAt / EnqueueDelayed: the
	// job is not dequeued before this time.
	RunAt time.Time `json:"run_at,omitzero"`
	// mu protects Metadata from concurrent access
	mu sync.Mutex `json:"-"`
}

// NewJob creates a new job with the given type and payload.
func NewJob[T any](jobType string, payload T) (*Job, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("queue: failed to marshal payload: %w", err)
	}

	return &Job{
		ID:        generateID(),
		Type:      jobType,
		Payload:   data,
		CreatedAt: time.Now(),
		Metadata:  make(map[string]string),
	}, nil
}

// UnmarshalPayload deserializes the job payload into the given type.
func (j *Job) UnmarshalPayload(v any) error {
	return json.Unmarshal(j.Payload, v)
}

// WithPriority sets the job priority (fluent API).
func (j *Job) WithPriority(p int) *Job {
	j.Priority = p
	return j
}

// WithMaxRetries sets the maximum retry count (fluent API).
func (j *Job) WithMaxRetries(n int) *Job {
	j.MaxRetries = n
	return j
}

// WithMetadata adds metadata to the job (fluent API).
// It is safe for concurrent use.
func (j *Job) WithMetadata(key, value string) *Job {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.Metadata == nil {
		j.Metadata = make(map[string]string)
	}
	j.Metadata[key] = value
	return j
}

// Config holds configuration for queue connections.
type Config struct {
	// Address is the DragonflyDB/Redis server address.
	Address string
	// Password for authentication.
	Password string
	// Database number.
	Database int
	// QueueName is the name of this queue.
	QueueName string
	// MaxRetries is the default total number of attempts, applied on
	// Enqueue to jobs whose MaxRetries is 0.
	MaxRetries int
}

// DefaultConfig returns sensible defaults.
func DefaultConfig() Config {
	return Config{
		Address:    "localhost:6379",
		QueueName:  "forest:jobs",
		MaxRetries: 3,
	}
}

// Handler processes jobs of a specific type.
type Handler func(ctx context.Context, job *Job) error

// runHandler calls h, turning a panic into an error so one bad job cannot
// crash the worker.
func runHandler(ctx context.Context, h Handler, job *Job) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("handler panic: %v", p)
		}
	}()
	return h(ctx, job)
}

// ErrDelayNotSupported is returned by EnqueueAt / EnqueueDelayed when the
// queue cannot hold jobs until a later time.
var ErrDelayNotSupported = errors.New("queue: delayed jobs are not supported by this queue")

// DelayedEnqueuer is implemented by queues that can hold a job until a given
// time: DragonflyQueue, AdvancedQueue, MemoryQueue, ShardedQueue and
// EventRecorder (when its inner queue supports it).
type DelayedEnqueuer interface {
	// EnqueueAt makes job available to Dequeue at or after at. It sets
	// job.RunAt. A time that is not in the future enqueues immediately.
	EnqueueAt(ctx context.Context, job *Job, at time.Time) error
}

// ScheduledCounter is implemented by queues that can report how many jobs
// are waiting for their RunAt time (not included in Len).
type ScheduledCounter interface {
	ScheduledLen(ctx context.Context) (int64, error)
}

// ScheduledLister is implemented by queues that can list jobs waiting for
// their RunAt time, soonest first. limit <= 0 means 100.
type ScheduledLister interface {
	ListScheduled(ctx context.Context, limit int) ([]*Job, error)
}

// EnqueueAt enqueues job on q so that it runs at or after at. It returns
// ErrDelayNotSupported if q does not implement DelayedEnqueuer and at is in
// the future.
func EnqueueAt(ctx context.Context, q Queue, job *Job, at time.Time) error {
	if de, ok := q.(DelayedEnqueuer); ok {
		return de.EnqueueAt(ctx, job, at)
	}
	if !at.After(time.Now()) {
		return q.Enqueue(ctx, job)
	}
	return ErrDelayNotSupported
}

// EnqueueDelayed enqueues job on q so that it runs after delay.
func EnqueueDelayed(ctx context.Context, q Queue, job *Job, delay time.Duration) error {
	return EnqueueAt(ctx, q, job, time.Now().Add(delay))
}

// applyConfigDefaults applies Config defaults to a job being enqueued.
func applyConfigDefaults(cfg Config, job *Job) {
	if job.MaxRetries <= 0 && cfg.MaxRetries > 0 {
		job.MaxRetries = cfg.MaxRetries
	}
}

// DLQMover is implemented by queues that support moving permanently failed jobs to a DLQ.
type DLQMover interface {
	MoveToDLQ(ctx context.Context, job *Job, reason string) error
}

// Worker processes jobs from a queue.
type Worker struct {
	queue    Queue
	runner   *jobRunner
	handlers map[string]Handler
	mu       sync.RWMutex
	stop     chan struct{}
	stopOnce sync.Once
}

// NewWorker creates a new queue worker.
func NewWorker(queue Queue) *Worker {
	return &Worker{
		queue:    queue,
		runner:   newJobRunner(queue),
		handlers: make(map[string]Handler),
		stop:     make(chan struct{}),
	}
}

// WithDLQ configures a dead letter queue for permanently failed jobs.
func (w *Worker) WithDLQ(dlq *DLQ, workerID ...string) *Worker {
	w.runner.dlq = dlq
	if len(workerID) > 0 {
		w.runner.workerID = workerID[0]
	}
	return w
}

// WithWorkerID sets the ID reported in DLQ entries and status events.
func (w *Worker) WithWorkerID(id string) *Worker {
	w.runner.workerID = id
	return w
}

// WithMaxRetries sets the default total attempts for jobs whose MaxRetries
// is 0. Call before Start. Queues created with a Config (DragonflyQueue,
// MemoryQueue) already apply Config.MaxRetries on Enqueue.
func (w *Worker) WithMaxRetries(n int) *Worker {
	w.runner.defaultMaxRetries = n
	return w
}

// OnStatus registers a listener for job status changes (running, completed,
// pending+Retrying, failed). Listeners run synchronously on the worker
// goroutine. It is safe to call at any time.
func (w *Worker) OnStatus(fn StatusListener) *Worker {
	w.runner.addListener(fn)
	return w
}

// Stats returns a snapshot of the worker's activity counters.
func (w *Worker) Stats() WorkerStats {
	return w.runner.stats()
}

// Handle registers a handler for a job type.
func (w *Worker) Handle(jobType string, handler Handler) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.handlers[jobType] = handler
}

// Start begins processing jobs with concurrency goroutines. It does not block.
func (w *Worker) Start(ctx context.Context, concurrency int) {
	w.runner.markStarted()
	for i := 0; i < concurrency; i++ {
		w.runner.workers.Add(1)
		go w.processLoop(ctx)
	}
}

// Stop signals the worker to stop processing.
func (w *Worker) Stop() {
	w.stopOnce.Do(func() {
		close(w.stop)
	})
}

func (w *Worker) processLoop(ctx context.Context) {
	defer w.runner.workers.Add(-1)
	for {
		select {
		case <-w.stop:
			return
		case <-ctx.Done():
			return
		default:
			job, err := w.queue.Dequeue(ctx, 5*time.Second)
			if err != nil {
				// Avoid a hot loop when the backend is unavailable.
				select {
				case <-w.stop:
					return
				case <-ctx.Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
				continue
			}
			if job == nil {
				continue
			}

			w.processJob(ctx, job)
		}
	}
}

func (w *Worker) processJob(ctx context.Context, job *Job) {
	w.mu.RLock()
	handler, ok := w.handlers[job.Type]
	w.mu.RUnlock()
	if !ok {
		// No handler for this job type; move to DLQ if available so it isn't silently lost.
		w.runner.noHandler(ctx, job)
		return
	}

	w.runner.run(ctx, job, handler)
}

// generateID creates a unique job ID using crypto/rand.
// Returns a UUID-like hex string that is unique across all calls.
func generateID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// Fallback to timestamp if crypto/rand fails
		return fmt.Sprintf("%d-%d", time.Now().UnixNano(), time.Now().UnixNano()%1000000)
	}
	return hex.EncodeToString(b)
}
