# Enqueue and schedule jobs

Move trail indexing out of an HTTP request, return a job ID and decide which updates can wait.

## Enqueue a published revision

A publication endpoint should respond after the trail revision has been committed and accepted for indexing. Pass the worker a stable trail ID and revision. The worker can load the authoritative record from storage. Keeping content and credentials out of the payload also reduces what can surface in queue inspection tools.

```go
package example

import (
	"context"
	"errors"
	"time"

	"github.com/nuulabhq/goforest/queue"
)

const IndexJob = "trail.index.v1"

type Revision struct {
	Trail string `json:"trail"`
	Rev   int    `json:"rev"`
}

func QueueRevision(ctx context.Context, q queue.Queue, rev Revision, urgent bool, delay time.Duration) (string, error) {
	if rev.Trail == "" || rev.Rev < 1 {
		return "", errors.New("invalid trail revision")
	}
	job, err := queue.NewJob(IndexJob, rev)
	if err != nil {
		return "", err
	}
	if urgent {
		job.WithPriority(10)
	}
	if delay > 0 {
		err = queue.EnqueueDelayed(ctx, q, job, delay)
	} else {
		err = q.Enqueue(ctx, job)
	}
	if err != nil {
		return "", err
	}
	return job.ID, nil
}
```

Use `QueueRevision` from the HTTP handler after checking the caller’s access. For a newly closed trail, choose immediate work with elevated priority. Return the job ID for status lookup and avoid promising that the index is already current.

```go
id, err := QueueRevision(c.Context(), jobs, Revision{Trail: "cedar", Rev: 17}, true, 0)
if err != nil { return err }
return c.JSON(202, map[string]string{"job_id": id})
```

A routine refresh can wait until other work has finished. Delayed delivery depends on the selected backend and its scheduler. A future eligibility time does not guarantee an exact start time.

```go
id, err := QueueRevision(ctx, jobs, Revision{Trail: "pine", Rev: 6}, false, 10*time.Minute)
```

## Coordinate database writes and enqueueing

A process can stop after the revision commits and before queueing succeeds. If the update must never be missed, store an outbox entry with the revision in the database transaction. A relay can retry the enqueue. Make the [worker](/docs/ai-workflows-mcp/workers) idempotent using the trail and revision, and prefer the newest revision when jobs arrive out of order. [PostgreSQL queues](/docs/ai-workflows-mcp/postgres-queues) also support explicit submission deduplication.

## Define what the worker needs

A successful HTTP response can tell a ranger that an update was accepted for processing. It cannot promise that the search index already reflects the change. Return the job ID after `Enqueue` succeeds and expose completion separately if the client needs to wait.

Consider a job type such as `trail.index.v1`. Its payload carries the trail ID and revision. An indexer can load the corresponding record and refuse to overwrite a newer revision. Sending a full database row instead can accidentally retain details the worker does not need. The version suffix also gives you a way to deploy a new consumer before switching producers.

## Verify priority and delay locally

[NewMemoryQueue](/reference/queue#NewMemoryQueue) supports priority, scheduling and a dead-letter list within one process. Save the following as `enqueue_test.go` and run `go test -v enqueue_test.go`. The future deadline keeps this test independent of the speed of the machine.

```go
package example_test

import (
	"testing"
	"time"

	"github.com/nuulabhq/goforest/queue"
)

type Revision struct {
	Trail string `json:"trail"`
	Rev   int    `json:"rev"`
}

func TestIndexOrder(t *testing.T) {
	ctx := t.Context()
	q := queue.NewMemoryQueue(queue.DefaultConfig())
	defer q.Close()
	makeJob := func(id string) *queue.Job {
		t.Helper()
		job, err := queue.NewJob("trail.index.v1", Revision{Trail: id, Rev: 3})
		if err != nil {
			t.Fatal(err)
		}
		return job
	}

	for _, job := range []*queue.Job{makeJob("ash"), makeJob("cedar").WithPriority(10)} {
		if err := q.Enqueue(ctx, job); err != nil {
			t.Fatal(err)
		}
	}
	if err := queue.EnqueueDelayed(ctx, q, makeJob("elm"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if n, err := q.ScheduledLen(ctx); err != nil || n != 1 {
		t.Fatalf("scheduled=%d err=%v", n, err)
	}
	for _, want := range []string{"cedar", "ash"} {
		job, err := q.Dequeue(ctx, time.Second)
		if err != nil || job == nil {
			t.Fatalf("wanted %s, got %v, %v", want, job, err)
		}
		var got Revision
		if err := job.UnmarshalPayload(&got); err != nil {
			t.Fatal(err)
		}
		if got.Trail != want || job.MaxRetries != 3 {
			t.Fatalf("got %+v with %d attempts", got, job.MaxRetries)
		}
	}
	if n, err := q.Len(ctx); err != nil || n != 0 {
		t.Fatalf("ready=%d err=%v", n, err)
	}
}
```

The urgent closure `cedar` comes first. The older ordinary job `ash` follows. At the end `Len` is zero while `ScheduledLen` remains one. Change both ready jobs to priority 10 and change the expected order to `ash`, `cedar`. The memory queue preserves insertion order within the same priority.

## Choose the backend deliberately

| Backend | Good first use | Operational detail |
| --- | --- | --- |
| `NewMemoryQueue` | Local tests and a single process | Jobs are copied on enqueue. Restarting loses waiting jobs. |
| `NewDragonflyQueue` | Producers and workers in different processes using Redis-compatible storage | Ordinary jobs use a list, positive priorities use a sorted set and delayed jobs wait in another sorted set. |
| [PostgreSQL queue](/docs/ai-workflows-mcp/postgres-queues) | Work that must be reclaimed after a worker exits | A claim carries a lease. The consumer has to complete or fail the lease. |

[DefaultConfig](/reference/queue#DefaultConfig) uses `localhost:6379`, the key `forest:jobs` and three total attempts. A zero-value `Config{}` leaves the retry default unset. Set distinct queue names for environments that share a backend. Avoid running unrelated workers on a shared key when each knows only its own job types. An unknown type can go straight to dead letters.

`NewJob` encodes the payload immediately. Check its error before setting priority or metadata. Validate the decoded payload too. JSON decoding can succeed with missing fields filled with Go zero values. Reject a missing trail ID before touching the index.

## Make a job eligible later

Use [EnqueueAt](/reference/queue#EnqueueAt) for an absolute deadline and `EnqueueDelayed` for a duration. A past deadline makes the job ready immediately. A backend without delayed enqueue support returns `ErrDelayNotSupported` for a future deadline. Decide whether the caller should retry or choose a different backend before accepting the operation.

The due time establishes when a worker may claim the job. Actual execution also depends on polling, the available worker count and other eligible jobs. For Redis-compatible queues, dequeue promotes due entries. Monitor both ready and scheduled counts so a quiet ready queue does not conceal a large future backlog.

## Release a job after indexing

Suppose an index change should trigger a map refresh. Create a parent `trail.index.v1` job and a child `map.refresh.v1` job with `queue.NewJob`. Check both errors. Register the child *before* the parent can finish. Use [NewAdvancedQueue](/reference/queue#NewAdvancedQueue) with your Redis configuration and close the queue during shutdown to stop its scheduling goroutine.

```go
jobs, err := queue.NewAdvancedQueue(cfg)
if err != nil { return err }
defer jobs.Close()

if err := jobs.EnqueueWithDependency(ctx, child, parent.ID); err != nil {
    return err
}
if err := jobs.Enqueue(ctx, parent); err != nil {
    return err
}
```

After a successful index write, have the worker explicitly release the waiting jobs. Use a dependency manager connected to the same Redis database. In a separate process construct it there from the worker’s own connection.

```go
deps := queue.NewDependencyManager(jobs.Client())
worker.Handle("trail.index.v1", func(ctx context.Context, job *queue.Job) error {
    if err := indexRevision(ctx, job); err != nil {
        return err
    }
    return deps.Complete(ctx, job.ID, jobs)
})
```

With consumers stopped, inspect `deps.GetPendingDependents(ctx, parent.ID)`. Expect one waiting child. After the handler succeeds, expect an empty waiting list and a refresh job on the ready queue. Register a handler for that type too.

A handler returning nil does not release children automatically. A parent that never reaches the queue or ends in dead letters can leave waiting children. Release removes a child from its list before enqueueing it, so a process failure can also interrupt that handoff. Keep a durable record of important revisions, reconcile missing work and make refreshes idempotent.

## Handle partial failure

If the trail database commits and enqueue fails, an index update can disappear. For important changes, write a pending event alongside the domain change in the same transaction. Have a dispatcher submit pending records and retain the event ID as the worker's deduplication key. This also covers a crash between a successful enqueue and recording that success.

Run `go test -race ./queue` in the checkout. Next, [handle retries and dead letters](/docs/ai-workflows-mcp/workers) or inspect the background work in [TimberOps](/examples/timberops).
