# Run workers and recover failed jobs

Run a bounded indexing worker, observe retries and decide when to replay a failed job or repair its producer.

## Process a versioned indexing job

Start a worker during service startup and give it a process-lifetime context. Register a handler for the exact type produced by the [submission endpoint](/docs/ai-workflows-mcp/queues). Bind the database and indexing clients through a small interface so retries repeat the same operation with the same identifiers.

```go
package example

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nuulabhq/goforest/queue"
)

type Indexer interface {
	IndexRevision(context.Context, string, int) error
}

func StartIndexWorker(ctx context.Context, q queue.Queue, id string, index Indexer) *queue.Worker {
	worker := queue.NewWorker(q).WithWorkerID(id)
	worker.Handle("trail.index.v1", func(ctx context.Context, job *queue.Job) error {
		var rev struct {
			Trail string `json:"trail"`
			Rev   int    `json:"rev"`
		}
		if err := job.UnmarshalPayload(&rev); err != nil {
			return err
		}
		if rev.Trail == "" || rev.Rev < 1 {
			return errors.New("invalid trail revision")
		}
		call, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		return index.IndexRevision(call, rev.Trail, rev.Rev)
	})
	worker.OnStatus(func(event queue.StatusEvent) {
		if event.Status == queue.JobStatusFailed {
			slog.Error("index job failed", "id", event.Job.ID, "attempts", event.Job.Attempts)
		}
	})
	worker.Start(ctx, 4)
	return worker
}
```

For `{"trail":"cedar","rev":17}`, the handler requests exactly revision 17. A nil error marks success. A returned error can cause another attempt up to the configured limit. Make `IndexRevision` tolerate both an existing write for revision 17 and a newer revision that has already been indexed. A failed attempt can leave partial state in a remote system.

## Size and stop the worker

Four goroutines can execute four jobs concurrently per process. Set concurrency against the database connection budget and upstream rate limits. Register listeners before `Start`. Keep them quick and avoid logging entire payloads.

```go
worker := StartIndexWorker(serviceCtx, jobs, instanceID, index)
defer worker.Stop()
<-serviceCtx.Done()
stats := worker.Stats()
slog.Info("index worker stopping", "retried", stats.Retried, "failed", stats.Failed)
```

`Start` launches goroutines and returns. `Stop` signals the processing loops. A signal alone does not prove all active remote operations have finished. Coordinate shutdown with handlers before closing their shared dependencies. The [PostgreSQL worker](/docs/ai-workflows-mcp/postgres-queues) offers a dedicated processing loop for jobs that must retain a lease while running.

## Set the attempt budget

A trail indexer calls a remote search service. A temporary outage warrants a retry. A payload from an unsupported version requires a different handler. Counting both as an unlimited retry can keep the same bad record at the front of the queue.

For a [queue.Worker](/reference/queue#Worker), `MaxRetries` counts **total attempts**. With a budget of two, the first failure can be re-enqueued once. The second failure is terminal. An explicit job value takes priority. A queue can fill a missing value at enqueue time. `Worker.WithMaxRetries` supplies a fallback when the job still has no positive budget.

## Observe the terminal event

This test installs the handler and listener before starting any worker. It waits for the terminal event instead of sleeping for an assumed processing time. Save it as `worker_test.go`, then run `go test -race -v worker_test.go`.

```go
package example_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/queue"
)

func TestIndexDeadLetter(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	q := queue.NewMemoryQueue(queue.Config{MaxRetries: 2})
	worker := queue.NewWorker(q).WithWorkerID("index-1")
	defer func() {
		worker.Stop()
		cancel()
		q.Close()
	}()

	job, err := queue.NewJob("trail.index.v1", map[string]string{"id": "cedar"})
	if err != nil {
		t.Fatal(err)
	}
	failed := make(chan queue.StatusEvent, 1)
	worker.OnStatus(func(e queue.StatusEvent) {
		if e.Status == queue.JobStatusFailed {
			failed <- e
		}
	})
	worker.Handle(job.Type, func(context.Context, *queue.Job) error {
		return errors.New("index offline")
	})
	if err := q.Enqueue(ctx, job); err != nil {
		t.Fatal(err)
	}
	worker.Start(ctx, 1)

	select {
	case event := <-failed:
		if event.Job.ID != job.ID || event.Job.Attempts != 2 {
			t.Fatalf("unexpected failed job: %+v", event.Job)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	stats := worker.Stats()
	if stats.Retried != 1 || stats.Failed != 1 || len(q.DLQJobs()) != 1 {
		t.Fatalf("stats=%+v dead=%d", stats, len(q.DLQJobs()))
	}
}
```

Expect one re-enqueue, one terminal failure and one dead-letter entry. Change the handler to return `nil` on its second call. Update the listener to wait for `JobStatusCompleted` and check `Completed == 1` and an empty dead-letter list. Keep `Retried == 1`. That counter records the earlier failure even when the job eventually succeeds.

## Plan for concurrency and shutdown

[Worker.Start](/reference/queue#Worker.Start) launches the requested number of goroutines and returns immediately. Passing zero starts no processing loops. Start with a concurrency the downstream connection pool can support. If four replicas each run eight goroutines, a single service can see 32 simultaneous requests.

Each loop calls `Dequeue` with a five-second timeout. `Stop` signals the loops to exit. It returns without joining handlers already running. Pass a service context to `Start` and propagate the handler context into downstream work. If shutdown must wait for a completed write, track the in-flight work in your service and give it a bounded drain period before closing shared resources. Configure a new worker instance when starting again after `Stop`.

Status listeners run synchronously on the worker goroutine. A full channel or slow network call in a listener can halt progress. Use a bounded handoff for telemetry and export queue length independently. A high `Processed` count with few completions often indicates repeated attempts.

## Assign a worker to one shard

Start with two independent queue configurations. Give each a distinct queue name, even when they use the same Redis server. Use the same ordered shard list on producers and consumers. [HashShard](/reference/queue#HashShard) selects by job ID. Two newly created jobs for one trail can land on different shards.

```go
east, west := queue.DefaultConfig(), queue.DefaultConfig()
east.QueueName, west.QueueName = "index:east", "index:west"
shards, err := queue.NewShardedQueue(queue.ShardedConfig{
    Shards: []queue.Config{east, west}, Strategy: queue.HashShard,
})
if err != nil { return err }
defer shards.Close()

worker := queue.NewPartitionedWorker(shards, 0)
worker.Handle("trail.index.v1", handleRevision)
worker.Start(serviceCtx, 2)
defer worker.Stop()
<-serviceCtx.Done()
```

Here `handleRevision` has the same signature as the handler in `StartIndexWorker`. This process reads only shard zero. Assign another worker to shard one. If jobs accumulate on one side, check the shard IDs and queue names before increasing concurrency. Run `go test ./queue -run TestPartitionedWorker_RetriesAndDeadLetters -v` for a local failure and retry check.

## Alert on a terminal failure

Configure the dead-letter store before calling `Start`. Here `redisClient` is a shared Redis client, and `webhookURL` is a Slack incoming webhook supplied by the deployment.

```go
dead := queue.NewDLQ(redisClient, "index-east")
dead.AddAlerter(queue.NewSlackAlerter(webhookURL, "#index-alerts"))
worker.WithDLQ(dead, "index-east-01")
```

After a successful push, the store starts each alert in a goroutine. A stored entry does not establish that Slack received it. Monitor queue depth separately. The alert includes the job type, ID, failure text and attempt count, so keep secrets and personal data out of errors. For tests, point the alerter at a local HTTP recorder.

## Replay carefully

1. Look up the job type, payload revision, last failure and worker ID. An unregistered type goes directly to dead letters.
2. Confirm whether an external write already committed before the handler returned its error. Check the business identifier even when the job ID looks new.
3. Deploy the compatible consumer or repair the dependency. Replay one known item and inspect the actual destination before releasing the rest.

The generic runner re-enqueues immediately while attempts remain. A failed enqueue also takes the terminal path. The runner tries an explicitly configured DLQ first, then a queue implementing `DLQMover`. Check storage directly during outages. The terminal event can still be emitted when writing to dead-letter storage fails.

## Batch an expensive operation

Use [NewBatchProcessor](/reference/queue#NewBatchProcessor) when the backend accepts a list of independent writes. Register the batch size with `HandleBatch`, then set `WithTimeout` to change the default five-second collection window. This timeout controls how long to collect jobs. Apply a separate deadline to the database call.

Return one error per input in the original order. A missing error slot counts as success, so allocate `make([]error, len(jobs))` before processing. A recovered panic fails the entire batch. Try `go test -race ./queue -run 'TestWorker_RetriesAndMovesToDLQ|TestBatchProcessor_MultiTypeNoDrop'` for focused regression tests. For renewable leases and delayed retries see [PostgreSQL queues](/docs/ai-workflows-mcp/postgres-queues).
