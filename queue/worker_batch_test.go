package queue_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/queue"
)

type dlqCapableQueue struct {
	mu      sync.Mutex
	jobs    []*queue.Job
	dlqJobs []*queue.Job
}

func (q *dlqCapableQueue) Enqueue(ctx context.Context, job *queue.Job) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.jobs = append(q.jobs, job)
	return nil
}

func (q *dlqCapableQueue) Dequeue(ctx context.Context, timeout time.Duration) (*queue.Job, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.jobs) == 0 {
		return nil, nil
	}
	j := q.jobs[0]
	q.jobs = q.jobs[1:]
	return j, nil
}

func (q *dlqCapableQueue) Peek(ctx context.Context) (*queue.Job, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.jobs) == 0 {
		return nil, nil
	}
	return q.jobs[0], nil
}

func (q *dlqCapableQueue) Len(ctx context.Context) (int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return int64(len(q.jobs)), nil
}

func (q *dlqCapableQueue) Close() error { return nil }

func (q *dlqCapableQueue) MoveToDLQ(ctx context.Context, job *queue.Job, reason string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	job.WithMetadata("dlq_reason", reason)
	q.dlqJobs = append(q.dlqJobs, job)
	return nil
}

func TestWorker_RetriesAndMovesToDLQ(t *testing.T) {
	q := &dlqCapableQueue{}
	worker := queue.NewWorker(q)

	var attempts int
	var mu sync.Mutex
	worker.Handle("fail_job", func(ctx context.Context, job *queue.Job) error {
		mu.Lock()
		attempts++
		mu.Unlock()
		return errors.New("boom")
	})

	job, _ := queue.NewJob("fail_job", map[string]string{"k": "v"})
	job.Metadata = nil // Ensure nil metadata doesn't panic
	job.WithMaxRetries(2)
	_ = q.Enqueue(context.Background(), job)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	worker.Start(ctx, 1)

	<-ctx.Done()
	worker.Stop()
	worker.Stop() // Idempotent stop should not panic

	mu.Lock()
	gotAttempts := attempts
	mu.Unlock()
	if gotAttempts != 2 {
		t.Fatalf("expected 2 attempts, got %d", gotAttempts)
	}

	q.mu.Lock()
	dlqLen := len(q.dlqJobs)
	q.mu.Unlock()
	if dlqLen != 1 {
		t.Fatalf("expected 1 job in DLQ, got %d", dlqLen)
	}
}

func TestBatchProcessor_MultiTypeNoDrop(t *testing.T) {
	q := &dlqCapableQueue{}
	bp := queue.NewBatchProcessor(q, nil)

	var mu sync.Mutex
	processedA := 0
	processedB := 0

	bp.HandleBatch("type_a", 2, func(ctx context.Context, jobs []*queue.Job) []error {
		mu.Lock()
		processedA += len(jobs)
		mu.Unlock()
		return make([]error, len(jobs))
	})
	bp.WithTimeout("type_a", 30*time.Millisecond)

	bp.HandleBatch("type_b", 2, func(ctx context.Context, jobs []*queue.Job) []error {
		mu.Lock()
		processedB += len(jobs)
		mu.Unlock()
		return make([]error, len(jobs))
	})
	bp.WithTimeout("type_b", 30*time.Millisecond)

	for i := 0; i < 3; i++ {
		ja, _ := queue.NewJob("type_a", i)
		jb, _ := queue.NewJob("type_b", i)
		_ = q.Enqueue(context.Background(), ja)
		_ = q.Enqueue(context.Background(), jb)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	bp.Start(ctx)
	<-ctx.Done()

	mu.Lock()
	defer mu.Unlock()
	if processedA != 3 || processedB != 3 {
		t.Fatalf("expected 3 type_a and 3 type_b processed without drops, got a=%d b=%d", processedA, processedB)
	}
}
