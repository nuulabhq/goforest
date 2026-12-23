// Package queue provides a DragonflyDB/Redis queue implementation.
package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// DragonflyQueue implements Queue using DragonflyDB (Redis-compatible).
type DragonflyQueue struct {
	client   *redis.Client
	config   Config
	queueKey string
	dlqKey   string // Dead Letter Queue
}

// NewDragonflyQueue creates a new DragonflyDB queue.
func NewDragonflyQueue(cfg Config) (*DragonflyQueue, error) {
	client := redis.NewClient(&redis.Options{
		Addr:     cfg.Address,
		Password: cfg.Password,
		DB:       cfg.Database,
	})

	// Test connection
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := client.Ping(ctx).Err(); err != nil {
		return nil, fmt.Errorf("queue: failed to connect to DragonflyDB: %w", err)
	}

	return &DragonflyQueue{
		client:   client,
		config:   cfg,
		queueKey: cfg.QueueName,
		dlqKey:   cfg.QueueName + ":dlq",
	}, nil
}

// Enqueue adds a job to the queue using LPUSH (or the priority sorted set
// when Priority > 0). Config.MaxRetries is applied to jobs with no MaxRetries.
func (dq *DragonflyQueue) Enqueue(ctx context.Context, job *Job) (err error) {
	endSpan := traceEnqueue(ctx, job, dq.queueKey, time.Time{})
	defer func() { endSpan(err) }()
	applyConfigDefaults(dq.config, job)
	data, err := json.Marshal(job)
	if err != nil {
		return fmt.Errorf("queue: failed to marshal job: %w", err)
	}

	if job.Priority > 0 {
		// Use sorted set for priority queue
		return dq.enqueuePriority(ctx, job, data)
	}

	// Standard FIFO queue
	if err := dq.client.LPush(ctx, dq.queueKey, data).Err(); err != nil {
		return fmt.Errorf("queue: enqueue failed: %w", err)
	}

	return nil
}

// enqueuePriority adds a job to the priority queue.
func (dq *DragonflyQueue) enqueuePriority(ctx context.Context, job *Job, data []byte) error {
	// Use score = priority (higher priority = higher score = dequeued first)
	member := redis.Z{
		Score:  float64(job.Priority),
		Member: data,
	}

	if err := dq.client.ZAdd(ctx, dq.queueKey+":priority", member).Err(); err != nil {
		return fmt.Errorf("queue: priority enqueue failed: %w", err)
	}

	return nil
}

// Dequeue retrieves and removes the next job using priority order first, then BRPOP.
func (dq *DragonflyQueue) Dequeue(ctx context.Context, timeout time.Duration) (*Job, error) {
	deadline := time.Now().Add(timeout)

	for {
		// Move due delayed jobs onto the ready queues first.
		_, _ = dq.PromoteDue(ctx, 100)

		// Always check priority queue before blocking on standard queue.
		job, err := dq.dequeuePriority(ctx)
		if err == nil && job != nil {
			return job, nil
		}

		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil, nil
		}

		// Bound each BRPop wait slice so newly enqueued priority jobs aren't starved.
		slice := remaining
		if slice > time.Second {
			slice = time.Second
		}

		result, err := dq.client.BRPop(ctx, slice, dq.queueKey).Result()
		if err != nil {
			if err == redis.Nil {
				continue
			}
			return nil, fmt.Errorf("queue: dequeue failed: %w", err)
		}

		if len(result) < 2 {
			continue
		}

		var job2 Job
		if err := json.Unmarshal([]byte(result[1]), &job2); err != nil {
			return nil, fmt.Errorf("queue: failed to unmarshal job: %w", err)
		}

		return &job2, nil
	}
}

// scheduledKey is the sorted set holding delayed jobs (score = unix seconds).
func (dq *DragonflyQueue) scheduledKey() string {
	return dq.queueKey + ":scheduled"
}

// EnqueueAt stores job in the <name>:scheduled sorted set until at. Due jobs
// are moved to the ready queue by Dequeue (so any Worker picks them up) and
// by a running Scheduler. A time that is not in the future enqueues
// immediately. Config.MaxRetries is applied as in Enqueue.
func (dq *DragonflyQueue) EnqueueAt(ctx context.Context, job *Job, at time.Time) (err error) {
	applyConfigDefaults(dq.config, job)
	if !at.After(time.Now()) {
		return dq.Enqueue(ctx, job)
	}
	endSpan := traceEnqueue(ctx, job, dq.queueKey, at)
	defer func() { endSpan(err) }()
	job.RunAt = at
	data, err := json.Marshal(job)
	if err != nil {
		return fmt.Errorf("queue: failed to marshal job: %w", err)
	}
	if err := dq.client.ZAdd(ctx, dq.scheduledKey(), redis.Z{
		Score:  unixSeconds(at),
		Member: data,
	}).Err(); err != nil {
		return fmt.Errorf("queue: schedule failed: %w", err)
	}
	return nil
}

// EnqueueDelayed is EnqueueAt(ctx, job, time.Now().Add(delay)).
func (dq *DragonflyQueue) EnqueueDelayed(ctx context.Context, job *Job, delay time.Duration) error {
	return dq.EnqueueAt(ctx, job, time.Now().Add(delay))
}

// ScheduledLen returns the number of delayed jobs not yet due or promoted.
func (dq *DragonflyQueue) ScheduledLen(ctx context.Context) (int64, error) {
	return dq.client.ZCard(ctx, dq.scheduledKey()).Result()
}

// ListScheduled returns up to limit delayed jobs, soonest first.
func (dq *DragonflyQueue) ListScheduled(ctx context.Context, limit int) ([]*Job, error) {
	if limit <= 0 {
		limit = 100
	}
	members, err := dq.client.ZRange(ctx, dq.scheduledKey(), 0, int64(limit-1)).Result()
	if err != nil && err != redis.Nil {
		return nil, err
	}
	out := make([]*Job, 0, len(members))
	for _, m := range members {
		var job Job
		if json.Unmarshal([]byte(m), &job) == nil {
			out = append(out, &job)
		}
	}
	return out, nil
}

// PromoteDue moves up to limit delayed jobs whose time has come onto the
// ready queue and returns how many were moved. Each job is claimed with ZREM
// first, so concurrent promoters (several workers or schedulers) never
// enqueue the same job twice.
func (dq *DragonflyQueue) PromoteDue(ctx context.Context, limit int64) (int, error) {
	if limit <= 0 {
		limit = 100
	}
	members, err := dq.client.ZRangeByScore(ctx, dq.scheduledKey(), &redis.ZRangeBy{
		Min:   "-inf",
		Max:   strconv.FormatFloat(unixSeconds(time.Now()), 'f', -1, 64),
		Count: limit,
	}).Result()
	if err != nil {
		if err == redis.Nil {
			return 0, nil
		}
		return 0, err
	}
	moved := 0
	for _, m := range members {
		removed, err := dq.client.ZRem(ctx, dq.scheduledKey(), m).Result()
		if err != nil || removed == 0 {
			continue // claimed by someone else
		}
		var job Job
		if err := json.Unmarshal([]byte(m), &job); err != nil {
			continue
		}
		if err := dq.Enqueue(ctx, &job); err != nil {
			// Put it back so it isn't lost.
			dq.client.ZAdd(ctx, dq.scheduledKey(), redis.Z{Score: unixSeconds(time.Now()), Member: m})
			return moved, err
		}
		moved++
	}
	return moved, nil
}

func unixSeconds(t time.Time) float64 {
	return float64(t.UnixNano()) / 1e9
}

// dequeuePriority retrieves from the priority queue.
func (dq *DragonflyQueue) dequeuePriority(ctx context.Context) (*Job, error) {
	// Get highest priority item (highest score)
	result, err := dq.client.ZPopMax(ctx, dq.queueKey+":priority", 1).Result()
	if err != nil {
		if err == redis.Nil {
			return nil, nil
		}
		return nil, err
	}

	if len(result) == 0 {
		return nil, nil
	}

	var job Job
	data, ok := result[0].Member.(string)
	if !ok {
		return nil, fmt.Errorf("queue: unexpected member type")
	}

	if err := json.Unmarshal([]byte(data), &job); err != nil {
		return nil, err
	}

	return &job, nil
}

// Peek returns the next job without removing it.
func (dq *DragonflyQueue) Peek(ctx context.Context) (*Job, error) {
	// Check priority queue first
	result, err := dq.client.ZRevRange(ctx, dq.queueKey+":priority", 0, 0).Result()
	if err == nil && len(result) > 0 {
		var job Job
		if err := json.Unmarshal([]byte(result[0]), &job); err == nil {
			return &job, nil
		}
	}

	// Check standard queue
	data, err := dq.client.LIndex(ctx, dq.queueKey, -1).Bytes()
	if err != nil {
		if err == redis.Nil {
			return nil, nil
		}
		return nil, fmt.Errorf("queue: peek failed: %w", err)
	}

	var job Job
	if err := json.Unmarshal(data, &job); err != nil {
		return nil, fmt.Errorf("queue: failed to unmarshal job: %w", err)
	}

	return &job, nil
}

// Len returns the total number of jobs in both queues.
func (dq *DragonflyQueue) Len(ctx context.Context) (int64, error) {
	// Count standard queue
	listLen, err := dq.client.LLen(ctx, dq.queueKey).Result()
	if err != nil {
		return 0, err
	}

	// Count priority queue
	zsetLen, err := dq.client.ZCard(ctx, dq.queueKey+":priority").Result()
	if err != nil {
		return listLen, nil // Return list length if zset fails
	}

	return listLen + zsetLen, nil
}

// Close closes the DragonflyDB connection.
func (dq *DragonflyQueue) Close() error {
	return dq.client.Close()
}

// MoveToDLQ moves a failed job to the dead letter queue.
func (dq *DragonflyQueue) MoveToDLQ(ctx context.Context, job *Job, reason string) error {
	job.WithMetadata("dlq_reason", reason)
	job.WithMetadata("dlq_time", time.Now().Format(time.RFC3339))

	data, err := json.Marshal(job)
	if err != nil {
		return err
	}

	return dq.client.LPush(ctx, dq.dlqKey, data).Err()
}

// GetDLQJobs retrieves jobs from the dead letter queue.
func (dq *DragonflyQueue) GetDLQJobs(ctx context.Context, count int64) ([]*Job, error) {
	results, err := dq.client.LRange(ctx, dq.dlqKey, 0, count-1).Result()
	if err != nil {
		return nil, err
	}

	jobs := make([]*Job, 0, len(results))
	for _, data := range results {
		var job Job
		if err := json.Unmarshal([]byte(data), &job); err == nil {
			jobs = append(jobs, &job)
		}
	}

	return jobs, nil
}

// Client returns the underlying Redis client.
func (dq *DragonflyQueue) Client() *redis.Client {
	return dq.client
}
