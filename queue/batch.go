// Package queue provides batch processing and progress tracking.
package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/trace"
	"github.com/redis/go-redis/v9"
)

// BatchProcessor processes jobs in batches for efficiency.
type BatchProcessor struct {
	runner        *jobRunner
	queue         Queue
	client        *redis.Client
	handlers      map[string]BatchHandler
	batchSizes    map[string]int
	batchTimeouts map[string]time.Duration
	mu            sync.RWMutex
}

// BatchHandler processes a batch of jobs.
type BatchHandler func(ctx context.Context, jobs []*Job) []error

// NewBatchProcessor creates a new batch processor.
func NewBatchProcessor(queue Queue, client *redis.Client) *BatchProcessor {
	return &BatchProcessor{
		runner:        newJobRunner(queue),
		queue:         queue,
		client:        client,
		handlers:      make(map[string]BatchHandler),
		batchSizes:    make(map[string]int),
		batchTimeouts: make(map[string]time.Duration),
	}
}

// WithDLQ sends jobs that run out of attempts to dlq. Without it, they go to
// the queue's MoveToDLQ when the queue implements DLQMover.
func (bp *BatchProcessor) WithDLQ(dlq *DLQ, workerID ...string) *BatchProcessor {
	bp.runner.dlq = dlq
	if len(workerID) > 0 {
		bp.runner.workerID = workerID[0]
	}
	return bp
}

// WithMaxRetries sets the default total attempts for jobs whose MaxRetries is 0.
func (bp *BatchProcessor) WithMaxRetries(n int) *BatchProcessor {
	bp.runner.defaultMaxRetries = n
	return bp
}

// OnStatus registers a listener for job status changes.
func (bp *BatchProcessor) OnStatus(fn StatusListener) *BatchProcessor {
	bp.runner.addListener(fn)
	return bp
}

// Stats returns a snapshot of the processor's activity counters. Workers is
// the number of running per-type batch loops.
func (bp *BatchProcessor) Stats() WorkerStats {
	return bp.runner.stats()
}

// HandleBatch registers a batch handler for a job type.
func (bp *BatchProcessor) HandleBatch(jobType string, batchSize int, handler BatchHandler) {
	bp.mu.Lock()
	defer bp.mu.Unlock()
	bp.handlers[jobType] = handler
	bp.batchSizes[jobType] = batchSize
	bp.batchTimeouts[jobType] = 5 * time.Second // Default timeout
}

// WithTimeout sets the batch collection timeout.
func (bp *BatchProcessor) WithTimeout(jobType string, timeout time.Duration) *BatchProcessor {
	bp.mu.Lock()
	defer bp.mu.Unlock()
	bp.batchTimeouts[jobType] = timeout
	return bp
}

// Start begins batch processing using a single queue dispatcher routed by job type.
func (bp *BatchProcessor) Start(ctx context.Context) {
	bp.runner.markStarted()
	bp.mu.RLock()
	channels := make(map[string]chan *Job, len(bp.handlers))
	for jobType := range bp.handlers {
		bufSize := bp.batchSizes[jobType] * 2
		if bufSize < 16 {
			bufSize = 16
		}
		ch := make(chan *Job, bufSize)
		channels[jobType] = ch
		bp.runner.workers.Add(1)
		go bp.processBatches(ctx, jobType, ch)
	}
	bp.mu.RUnlock()

	if len(channels) > 0 {
		go bp.dispatchLoop(ctx, channels)
	}
}

func (bp *BatchProcessor) dispatchLoop(ctx context.Context, channels map[string]chan *Job) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		job, err := bp.queue.Dequeue(ctx, 1*time.Second)
		if err != nil || job == nil {
			continue
		}

		ch, ok := channels[job.Type]
		if !ok {
			// Unregistered job type: re-enqueue so it isn't dropped.
			_ = bp.queue.Enqueue(ctx, job)
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Millisecond):
			}
			continue
		}

		select {
		case ch <- job:
		case <-ctx.Done():
			_ = bp.queue.Enqueue(ctx, job)
			return
		}
	}
}

func (bp *BatchProcessor) processBatches(ctx context.Context, jobType string, ch <-chan *Job) {
	defer bp.runner.workers.Add(-1)
	bp.mu.RLock()
	batchSize := bp.batchSizes[jobType]
	timeout := bp.batchTimeouts[jobType]
	handler := bp.handlers[jobType]
	bp.mu.RUnlock()

	if batchSize <= 0 {
		batchSize = 1
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}

	for {
		// Wait for first job in batch
		var first *Job
		select {
		case <-ctx.Done():
			return
		case first = <-ch:
		}

		batch := make([]*Job, 1, batchSize)
		batch[0] = first
		timer := time.NewTimer(timeout)

	collect:
		for len(batch) < batchSize {
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				break collect
			case job := <-ch:
				batch = append(batch, job)
			}
		}
		timer.Stop()

		bp.runBatch(ctx, handler, batch)
	}
}

// runBatch runs one batch and records each job's outcome. Failed jobs are
// re-enqueued while Attempts < MaxRetries and otherwise sent to the DLQ.
//
// Tracing: the batch gets its own job span ("batch <type>", attrs batch_size
// and job_ids), and every job gets a job span in its own trace (continuing
// the trace stored at enqueue, or under the batch span when it has none)
// carrying batch_trace_id / batch_span_id, so either side leads to the other.
func (bp *BatchProcessor) runBatch(ctx context.Context, handler BatchHandler, batch []*Job) {
	baseCtx := ctx
	var batchSpan *trace.Span
	jobCtxs := make([]context.Context, len(batch))
	jobSpans := make([]*trace.Span, len(batch))
	if trace.Enabled(ctx) && len(batch) > 0 {
		ids := make([]string, len(batch))
		for i, job := range batch {
			ids[i] = job.ID
		}
		ctx, batchSpan = trace.Start(ctx, trace.KindJob, "batch "+batch[0].Type, trace.WithAttrs(map[string]any{
			trace.AttrJobType: batch[0].Type, "batch_size": len(batch), "job_ids": ids, trace.AttrWorkerID: bp.runner.workerID,
		}))
	}
	btid, bsid := batchSpan.IDs()
	starts := make([]time.Time, len(batch))
	for i, job := range batch {
		bp.runner.applyDefaults(job)
		parent := baseCtx
		if _, _, linked := job.traceParent(); !linked {
			parent = ctx // no trace of its own: nest under the batch span
		}
		jobCtxs[i], jobSpans[i] = startJobSpan(parent, job, bp.runner.workerID, nil)
		if btid != "" {
			jobSpans[i].SetAttrs(map[string]any{"batch_trace_id": btid, "batch_span_id": bsid})
		}
		starts[i] = bp.runner.begin(job)
	}

	errs, panicErr := func() (errs []error, perr error) {
		defer func() {
			if p := recover(); p != nil {
				perr = fmt.Errorf("batch handler panic: %v", p)
			}
		}()
		return handler(ctx, batch), nil
	}()

	failed := 0
	for i, job := range batch {
		var err error
		switch {
		case panicErr != nil:
			err = panicErr
		case i < len(errs):
			err = errs[i]
		}
		bp.runner.finish(jobCtxs[i], job, err, starts[i])
		jobSpans[i].End(err)
		if err != nil {
			failed++
		}
	}
	batchSpan.SetAttr("failed", failed)
	if panicErr != nil {
		batchSpan.End(panicErr)
	} else if failed > 0 {
		batchSpan.EndStatus(trace.StatusError, fmt.Sprintf("%d of %d jobs failed", failed, len(batch)))
	} else {
		batchSpan.End(nil)
	}
}

// ProgressTracker tracks job progress.
type ProgressTracker struct {
	client    *redis.Client
	keyPrefix string
}

// Progress represents job progress.
type Progress struct {
	JobID        string    `json:"job_id"`
	Percent      int       `json:"percent"`
	Message      string    `json:"message"`
	StartedAt    time.Time `json:"started_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	EstimatedEnd time.Time `json:"estimated_end,omitempty"`
}

// NewProgressTracker creates a progress tracker.
func NewProgressTracker(client *redis.Client) *ProgressTracker {
	return &ProgressTracker{
		client:    client,
		keyPrefix: "forest:progress",
	}
}

// Start marks a job as started.
func (pt *ProgressTracker) Start(ctx context.Context, jobID string) error {
	progress := Progress{
		JobID:     jobID,
		Percent:   0,
		Message:   "Started",
		StartedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	return pt.save(ctx, progress)
}

// Update updates job progress.
func (pt *ProgressTracker) Update(ctx context.Context, jobID string, percent int, message string) error {
	key := fmt.Sprintf("%s:%s", pt.keyPrefix, jobID)

	// Get existing progress
	data, err := pt.client.Get(ctx, key).Bytes()
	if err != nil {
		return err
	}

	var progress Progress
	if err := json.Unmarshal(data, &progress); err != nil {
		return err
	}

	progress.Percent = percent
	progress.Message = message
	progress.UpdatedAt = time.Now()

	// Estimate completion time
	if percent > 0 {
		elapsed := time.Since(progress.StartedAt)
		estimated := time.Duration(float64(elapsed) / float64(percent) * 100)
		progress.EstimatedEnd = progress.StartedAt.Add(estimated)
	}

	return pt.save(ctx, progress)
}

// Get retrieves current progress.
func (pt *ProgressTracker) Get(ctx context.Context, jobID string) (*Progress, error) {
	key := fmt.Sprintf("%s:%s", pt.keyPrefix, jobID)

	data, err := pt.client.Get(ctx, key).Bytes()
	if err != nil {
		if err == redis.Nil {
			return nil, nil
		}
		return nil, err
	}

	var progress Progress
	if err := json.Unmarshal(data, &progress); err != nil {
		return nil, err
	}

	return &progress, nil
}

// Complete marks a job as complete.
func (pt *ProgressTracker) Complete(ctx context.Context, jobID string) error {
	return pt.Update(ctx, jobID, 100, "Complete")
}

// Fail marks a job as failed.
func (pt *ProgressTracker) Fail(ctx context.Context, jobID string, errorMsg string) error {
	key := fmt.Sprintf("%s:%s", pt.keyPrefix, jobID)

	data, _ := pt.client.Get(ctx, key).Bytes()

	var progress Progress
	json.Unmarshal(data, &progress)

	progress.Message = "Failed: " + errorMsg
	progress.UpdatedAt = time.Now()

	return pt.save(ctx, progress)
}

func (pt *ProgressTracker) save(ctx context.Context, progress Progress) error {
	key := fmt.Sprintf("%s:%s", pt.keyPrefix, progress.JobID)

	data, err := json.Marshal(progress)
	if err != nil {
		return err
	}

	// Keep progress for 24 hours
	return pt.client.Set(ctx, key, data, 24*time.Hour).Err()
}

// ProgressJob wraps a job with progress tracking.
type ProgressJob struct {
	*Job
	tracker *ProgressTracker
}

// NewProgressJob creates a job with progress tracking.
func NewProgressJob(job *Job, tracker *ProgressTracker) *ProgressJob {
	return &ProgressJob{
		Job:     job,
		tracker: tracker,
	}
}

// UpdateProgress updates this job's progress.
func (pj *ProgressJob) UpdateProgress(ctx context.Context, percent int, message string) error {
	return pj.tracker.Update(ctx, pj.ID, percent, message)
}
