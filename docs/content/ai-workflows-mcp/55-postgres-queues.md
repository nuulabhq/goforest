# Lease jobs with PostgreSQL

Deduplicate trail imports in PostgreSQL and process them with renewable leases so another worker can recover interrupted jobs.

## Publish one import per revision

An ingestion service needs to recover after a worker exits mid-import. Use [pgqueue.Open](/reference/queue/pgqueue#Open) with a shared database and queue name on both sides. Pass a stable business key to `EnqueueUnique` so a duplicate submission can recover the original job ID.

```go
package example

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nuulabhq/goforest/queue"
	"github.com/nuulabhq/goforest/queue/pgqueue"
)

type Import struct {
	Trail    string `json:"trail"`
	Revision int    `json:"revision"`
}

func OpenImports(ctx context.Context, databaseURL string) (*pgqueue.Queue, error) {
	return pgqueue.Open(ctx, databaseURL, pgqueue.Config{
		Queue: "trail-imports", LeaseDuration: 90 * time.Second, ReapGrace: 30 * time.Second,
	})
}

func Submit(ctx context.Context, q *pgqueue.Queue, in Import) (string, bool, error) {
	if in.Trail == "" || in.Revision < 1 {
		return "", false, errors.New("invalid revision")
	}
	job, err := queue.NewJob("trail.import", in)
	if err != nil {
		return "", false, err
	}
	key := fmt.Sprintf("trail.import:%s:%d", in.Trail, in.Revision)
	created, err := q.EnqueueUnique(ctx, job, key)
	if err != nil {
		return "", false, err
	}
	return job.ID, created, nil
}

func ProcessImports(ctx context.Context, q *pgqueue.Queue, ingest func(context.Context, Import) error) error {
	return q.Process(ctx, func(jobCtx context.Context, j *queue.Job) error {
		var input Import
		if err := j.UnmarshalPayload(&input); err != nil {
			return pgqueue.Permanent(err)
		}
		if input.Trail == "" || input.Revision < 1 {
			return pgqueue.Permanent(errors.New("invalid revision"))
		}
		return ingest(jobCtx, input)
	}, pgqueue.ProcessOptions{
		Concurrency: 3, Types: []string{"trail.import"},
		OnError: func(err error) { slog.Error("import queue", "error", err) },
	})
}
```

A repeated submission for Cedar revision 17 should return the original ID with `created == false` while that key remains associated with the job. In a multi-tenant service include the tenant identifier in the payload and deduplication key. A stable key prevents duplicate submissions. Make the database update itself safe to repeat because the same leased job can run twice.

```go
q, err := OpenImports(ctx, cfg.DatabaseURL)
if err != nil { return err }
defer q.Close()
id, created, err := Submit(ctx, q, Import{Trail: "cedar", Revision: 17})
```

Run the consumer in a supervised worker process. `Process` blocks until cancellation and sends infrastructure errors to `OnError`. Handler failures follow the retry policy. Use `Permanent` only when repeating the same payload cannot fix the issue.

```go
err := ProcessImports(workerCtx, q, service.Ingest)
if errors.Is(err, context.Canceled) && workerCtx.Err() != nil { return nil }
return err
```

A lost lease cancels the handler context. Pass it through every downstream operation and check cancellation before committing work. For a single manually controlled job, the claim and heartbeat API below exposes the same lifecycle.

## Understand what a claim buys you

A worker can exit after it starts copying a large file. Removing that job permanently when processing begins would leave no record to recover. [pgqueue](/reference/queue/pgqueue) keeps a row with a temporary lease. A claim uses `FOR UPDATE SKIP LOCKED` and records ownership in the same statement. Other workers can claim different rows without waiting on the first one.

When the worker reports success, the queue checks the lease ID against the current row. A late response from a previous worker cannot complete a newly claimed job. That check covers the queue row. Your destination still needs to tolerate a repeated copy or index update.

## Run the smallest useful integration test

Use a dedicated PostgreSQL test database and set `FOREST_TEST_POSTGRES_URL` to its connection URL. This example creates the default queue tables if missing and leaves a completed job in an isolated queue. It skips with an explanation when the variable is absent.

Save as `lease_test.go`. Run `go test -v -count=1 lease_test.go` in a module with Forest and its PostgreSQL dependencies available. Run `go mod tidy` first if the module has never imported `queue/pgqueue`.

```go
package example_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/queue"
	"github.com/nuulabhq/goforest/queue/pgqueue"
)

func TestImportLease(t *testing.T) {
	url := os.Getenv("FOREST_TEST_POSTGRES_URL")
	if url == "" {
		t.Skip("set FOREST_TEST_POSTGRES_URL to a test database")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	newImport := func() *queue.Job {
		t.Helper()
		job, err := queue.NewJob("trail.import", "cedar-17")
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	first, repeat := newImport(), newImport()
	q, err := pgqueue.Open(ctx, url, pgqueue.Config{Queue: "tutorial-" + first.ID})
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	if created, err := q.EnqueueUnique(ctx, first, "cedar-17"); err != nil || !created {
		t.Fatalf("first submission: created=%v err=%v", created, err)
	}
	if created, err := q.EnqueueUnique(ctx, repeat, "cedar-17"); err != nil || created || repeat.ID != first.ID {
		t.Fatalf("duplicate: created=%v err=%v", created, err)
	}
	lease, err := q.Claim(ctx, nil)
	if err != nil || lease == nil || lease.Job.ID != first.ID {
		t.Fatalf("claim=%v err=%v", lease, err)
	}
	if err := lease.Heartbeat(ctx); err != nil {
		t.Fatal(err)
	}
	if err := lease.Complete(ctx, nil); err != nil {
		t.Fatal(err)
	}
}
```

The second submission resolves to the original job ID. Pick a key that describes a specific business operation, including its tenant and revision when needed. Keys are scoped to the queue. Purging a successful row frees its key, so choose retention to cover the expected duplicate delivery window.

## Run continuously

For a long-running worker prefer [Queue.Process](/reference/queue/pgqueue#Queue.Process). It handles heartbeat renewal, recovery of expired leases, panic handling and completion. Here `q` is an open PostgreSQL queue and `importTrail` has the signature `func(context.Context, string) error`.

```go
err := q.Process(ctx, func(ctx context.Context, job *queue.Job) error {
	var revision string
	if err := job.UnmarshalPayload(&revision); err != nil {
		return pgqueue.Permanent(err)
	}
	return importTrail(ctx, revision)
}, pgqueue.ProcessOptions{
	Concurrency: 2,
	Types: []string{"trail.import"},
	OnError: func(err error) { log.Printf("queue operation failed: %v", err) },
})
```

A permanent error sends the item directly to dead letters. A normal handler error consumes an attempt and can schedule a retry. The default delays start at one minute, then five and fifteen minutes, with jitter. With three total attempts the first two delays apply. `OnError` reports infrastructure errors such as failed claims or renewals. Track handler failures separately.

| Setting | Default | Operational implication |
| --- | --- | --- |
| `LeaseDuration` | 60 seconds | Pass the supplied context into downstream calls. A lost lease cancels the handler context. |
| `ReapGrace` | 30 seconds | Expiry alone does not immediately make the job ready. |
| `ReapInterval` | 10 seconds | A negative value disables the built-in reaper. Arrange another reaper if needed. |
| `PollInterval` | 250 milliseconds | Idle workers still query for work. Budget connections across replicas. |

If using a [generic worker](/docs/ai-workflows-mcp/workers), register `worker.OnStatus(q.StatusListener())` before starting. Without it a successful handler can leave a leased row awaiting recovery. The generic worker uses its own retry path.

## Deploy and diagnose

`Open` owns its pool. `New` accepts a shared pgx pool and leaves it open on queue shutdown. Both migrate the `forest_queue` schema by default. To separate database changes from service startup, run `Migrate` during deployment and configure `SkipMigrate` on the application.

Run `go test -count=1 -v ./queue/pgqueue` in the checkout with the test URL set. The integration tests create and remove their own schemas. In particular, `TestLeasesHeartbeatsAndReaper` exercises reclamation and `TestConcurrentClaimsAreExclusive` tests simultaneous workers. If a job appears twice, compare the lease IDs, the external receipt and the key retention window before using `RetryDead`.
