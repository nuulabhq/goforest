// Package queue provides queue sharding for horizontal scaling.
package queue

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"sort"
	"sync"
	"time"
)

// ShardedQueue distributes jobs across multiple queue shards.
type ShardedQueue struct {
	shards    []Queue
	numShards int
	strategy  ShardStrategy
	mu        sync.RWMutex
}

// ShardStrategy determines how to select a shard.
type ShardStrategy int

const (
	// HashShard uses consistent hashing on job ID.
	HashShard ShardStrategy = iota
	// RoundRobinShard distributes evenly.
	RoundRobinShard
	// LeastLoadedShard picks the shard with fewest jobs.
	LeastLoadedShard
)

// ShardedConfig configures the sharded queue.
type ShardedConfig struct {
	Shards   []Config // Config for each shard
	Strategy ShardStrategy
}

// NewShardedQueue creates a sharded queue.
func NewShardedQueue(cfg ShardedConfig) (*ShardedQueue, error) {
	if len(cfg.Shards) == 0 {
		return nil, fmt.Errorf("at least one shard required")
	}

	shards := make([]Queue, len(cfg.Shards))
	for i, shardCfg := range cfg.Shards {
		q, err := NewDragonflyQueue(shardCfg)
		if err != nil {
			// Close already created shards
			for j := 0; j < i; j++ {
				shards[j].Close()
			}
			return nil, fmt.Errorf("failed to create shard %d: %w", i, err)
		}
		shards[i] = q
	}

	return &ShardedQueue{
		shards:    shards,
		numShards: len(shards),
		strategy:  cfg.Strategy,
	}, nil
}

// NewShardedQueueFrom builds a sharded queue over existing queues (for
// example MemoryQueue shards in tests, or pre-configured DragonflyQueues).
func NewShardedQueueFrom(shards []Queue, strategy ShardStrategy) (*ShardedQueue, error) {
	if len(shards) == 0 {
		return nil, fmt.Errorf("at least one shard required")
	}
	return &ShardedQueue{
		shards:    append([]Queue(nil), shards...),
		numShards: len(shards),
		strategy:  strategy,
	}, nil
}

// Enqueue adds a job to a shard.
func (sq *ShardedQueue) Enqueue(ctx context.Context, job *Job) error {
	shard := sq.selectShard(ctx, job)
	return sq.shards[shard].Enqueue(ctx, job)
}

// Dequeue retrieves a job from any shard.
func (sq *ShardedQueue) Dequeue(ctx context.Context, timeout time.Duration) (*Job, error) {
	// Try each shard with a fraction of the timeout
	perShardTimeout := timeout / time.Duration(sq.numShards)
	if perShardTimeout < 100*time.Millisecond {
		perShardTimeout = 100 * time.Millisecond
	}

	for _, shard := range sq.shards {
		job, err := shard.Dequeue(ctx, perShardTimeout)
		if err == nil && job != nil {
			return job, nil
		}
	}

	return nil, nil
}

// DequeueFromShard retrieves a job from a specific shard.
func (sq *ShardedQueue) DequeueFromShard(ctx context.Context, shardID int, timeout time.Duration) (*Job, error) {
	if shardID < 0 || shardID >= sq.numShards {
		return nil, fmt.Errorf("invalid shard ID: %d", shardID)
	}
	return sq.shards[shardID].Dequeue(ctx, timeout)
}

// Peek returns the next job without removing it.
func (sq *ShardedQueue) Peek(ctx context.Context) (*Job, error) {
	for _, shard := range sq.shards {
		job, err := shard.Peek(ctx)
		if err == nil && job != nil {
			return job, nil
		}
	}
	return nil, nil
}

// Len returns total jobs across all shards.
func (sq *ShardedQueue) Len(ctx context.Context) (int64, error) {
	var total int64
	for _, shard := range sq.shards {
		count, err := shard.Len(ctx)
		if err != nil {
			return 0, err
		}
		total += count
	}
	return total, nil
}

// LenPerShard returns job count per shard.
func (sq *ShardedQueue) LenPerShard(ctx context.Context) ([]int64, error) {
	counts := make([]int64, sq.numShards)
	for i, shard := range sq.shards {
		count, err := shard.Len(ctx)
		if err != nil {
			return nil, err
		}
		counts[i] = count
	}
	return counts, nil
}

// Close closes all shards.
func (sq *ShardedQueue) Close() error {
	var lastErr error
	for _, shard := range sq.shards {
		if err := shard.Close(); err != nil {
			lastErr = err
		}
	}
	return lastErr
}

// NumShards returns the number of shards.
func (sq *ShardedQueue) NumShards() int {
	return sq.numShards
}

func (sq *ShardedQueue) selectShard(ctx context.Context, job *Job) int {
	switch sq.strategy {
	case HashShard:
		return sq.hashShard(job.ID)
	case RoundRobinShard:
		return sq.roundRobinShard()
	case LeastLoadedShard:
		return sq.leastLoadedShard(ctx)
	default:
		return sq.hashShard(job.ID)
	}
}

var roundRobinCounter uint64

func (sq *ShardedQueue) hashShard(id string) int {
	h := sha256.Sum256([]byte(id))
	num := binary.BigEndian.Uint64(h[:8])
	return int(num % uint64(sq.numShards))
}

func (sq *ShardedQueue) roundRobinShard() int {
	sq.mu.Lock()
	defer sq.mu.Unlock()
	roundRobinCounter++
	return int(roundRobinCounter % uint64(sq.numShards))
}

func (sq *ShardedQueue) leastLoadedShard(ctx context.Context) int {
	counts, err := sq.LenPerShard(ctx)
	if err != nil {
		return 0
	}

	minShard := 0
	minCount := counts[0]
	for i, count := range counts {
		if count < minCount {
			minCount = count
			minShard = i
		}
	}
	return minShard
}

// EnqueueAt schedules a job on the shard chosen for it (see
// DelayedEnqueuer). It returns ErrDelayNotSupported when that shard cannot
// delay jobs.
func (sq *ShardedQueue) EnqueueAt(ctx context.Context, job *Job, at time.Time) error {
	shard := sq.selectShard(ctx, job)
	return EnqueueAt(ctx, sq.shards[shard], job, at)
}

// EnqueueDelayed is EnqueueAt(ctx, job, time.Now().Add(delay)).
func (sq *ShardedQueue) EnqueueDelayed(ctx context.Context, job *Job, delay time.Duration) error {
	return sq.EnqueueAt(ctx, job, time.Now().Add(delay))
}

// ListScheduled merges delayed jobs from every shard that lists them, soonest first.
func (sq *ShardedQueue) ListScheduled(ctx context.Context, limit int) ([]*Job, error) {
	if limit <= 0 {
		limit = 100
	}
	var out []*Job
	for _, shard := range sq.shards {
		if sl, ok := shard.(ScheduledLister); ok {
			jobs, err := sl.ListScheduled(ctx, limit)
			if err != nil {
				return nil, err
			}
			out = append(out, jobs...)
		}
	}
	sort.SliceStable(out, func(i, k int) bool { return out[i].RunAt.Before(out[k].RunAt) })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ScheduledLen returns delayed jobs across all shards that report them.
func (sq *ShardedQueue) ScheduledLen(ctx context.Context) (int64, error) {
	var total int64
	for _, shard := range sq.shards {
		if sc, ok := shard.(ScheduledCounter); ok {
			n, err := sc.ScheduledLen(ctx)
			if err != nil {
				return 0, err
			}
			total += n
		}
	}
	return total, nil
}

// PartitionedWorker processes jobs from a specific shard. Failed jobs are
// retried on the same shard while Attempts < MaxRetries and then sent to the
// DLQ, exactly like Worker.
type PartitionedWorker struct {
	queue    *ShardedQueue
	shardID  int
	runner   *jobRunner
	mu       sync.RWMutex
	handlers map[string]Handler
	stop     chan struct{}
	stopOnce sync.Once
}

// NewPartitionedWorker creates a worker for a specific shard.
func NewPartitionedWorker(queue *ShardedQueue, shardID int) *PartitionedWorker {
	var shard Queue
	if shardID >= 0 && shardID < len(queue.shards) {
		shard = queue.shards[shardID]
	}
	return &PartitionedWorker{
		queue:    queue,
		shardID:  shardID,
		runner:   newJobRunner(shard),
		handlers: make(map[string]Handler),
		stop:     make(chan struct{}),
	}
}

// WithDLQ configures a dead letter queue for permanently failed jobs.
// Without it, failed jobs go to the shard's MoveToDLQ when supported.
func (pw *PartitionedWorker) WithDLQ(dlq *DLQ, workerID ...string) *PartitionedWorker {
	pw.runner.dlq = dlq
	if len(workerID) > 0 {
		pw.runner.workerID = workerID[0]
	}
	return pw
}

// WithMaxRetries sets the default total attempts for jobs whose MaxRetries is 0.
func (pw *PartitionedWorker) WithMaxRetries(n int) *PartitionedWorker {
	pw.runner.defaultMaxRetries = n
	return pw
}

// OnStatus registers a listener for job status changes.
func (pw *PartitionedWorker) OnStatus(fn StatusListener) *PartitionedWorker {
	pw.runner.addListener(fn)
	return pw
}

// Stats returns a snapshot of the worker's activity counters.
func (pw *PartitionedWorker) Stats() WorkerStats {
	return pw.runner.stats()
}

// Handle registers a handler.
func (pw *PartitionedWorker) Handle(jobType string, handler Handler) {
	pw.mu.Lock()
	defer pw.mu.Unlock()
	pw.handlers[jobType] = handler
}

// Start begins processing from the assigned shard.
func (pw *PartitionedWorker) Start(ctx context.Context, concurrency int) {
	pw.runner.markStarted()
	for i := 0; i < concurrency; i++ {
		pw.runner.workers.Add(1)
		go pw.processLoop(ctx)
	}
}

// Stop stops the worker. It is idempotent.
func (pw *PartitionedWorker) Stop() {
	pw.stopOnce.Do(func() { close(pw.stop) })
}

func (pw *PartitionedWorker) processLoop(ctx context.Context) {
	defer pw.runner.workers.Add(-1)
	for {
		select {
		case <-pw.stop:
			return
		case <-ctx.Done():
			return
		default:
			job, err := pw.queue.DequeueFromShard(ctx, pw.shardID, 5*time.Second)
			if err != nil {
				select {
				case <-pw.stop:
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
			pw.processJob(ctx, job)
		}
	}
}

func (pw *PartitionedWorker) processJob(ctx context.Context, job *Job) {
	pw.mu.RLock()
	handler, ok := pw.handlers[job.Type]
	pw.mu.RUnlock()
	if !ok {
		pw.runner.noHandler(ctx, job)
		return
	}
	pw.runner.run(ctx, job, handler, "shard", pw.shardID)
}
