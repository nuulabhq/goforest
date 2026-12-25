# Schedule recurring work

Plan an overnight index refresh, check the next calendar boundary and protect a long-running task from overlapping with the next tick.

## Schedule a weekday reconciliation

Use the Forest scheduler to reconcile yesterday’s published records with the search index. Keep the scheduled function small. A large reconciliation can enqueue jobs and return while a separate [worker pool](/docs/ai-workflows-mcp/workers) handles the records. Apply an explicit timeout and prevent concurrent runs within this process.

```go
package example

import (
	"context"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/schedule"
)

type Reconcile func(context.Context) error

func Registration(refresh Reconcile) func(*schedule.Scheduler) error {
	return func(s *schedule.Scheduler) error {
		return s.Cron("weekday-index", "30 7 * * MON-FRI", func(ctx context.Context) error {
			run, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			return refresh(run)
		}, schedule.WithoutOverlapping())
	}
}

func ScheduledIndex(refresh Reconcile) *forest.Module {
	return schedule.Module(Registration(refresh))
}
```

Add `ScheduledIndex` to the root modules. During initialization the module registers and validates the expression. At bootstrap the scheduler starts, and destruction waits for it to stop. Use a service-lifetime bootstrap context. A short request deadline could end the schedule as soon as the request finishes.

```go
app := forest.New([]*forest.Module{
    ScheduledIndex(index.EnqueueMissing),
}, forest.WithStandalone(true))
return app.RunStandalone(ctx)
```

The expression selects 07:30 on Monday through Friday. Check the process time zone and the next few calculated times before rollout. A separate scheduler per replica can fire the same job. Choose one active scheduler or deduplicate submissions by business date and park.

## Keep two replicas from running together

When several replicas register the same schedule, share a lock store and use the same job key on all of them. Wrap the callback before passing it to `Registration`. Here `manager` is a `*lock.Manager` backed by that shared store.

```go
guarded := lock.OnOneInstance(manager, "prod:weekday-index", index.EnqueueMissing,
    lock.WithTTL(2*time.Minute))
module := ScheduledIndex(guarded)
```

If another replica holds the lease, the call skips the task and returns nil. The winner releases the lease on return. A late replica can then acquire it for the same calendar occurrence. When exactly one submission per day matters, persist a unique key such as `weekday-index/2026-05-04/cedar` alongside the submission. Pass the supplied context through to the work so it can stop if renewal fails.

Run `go test ./lock -run TestOnOneInstanceWithoutOverlappingAndHTTPInterceptor -v` to see how a competing callback is skipped.

## Run a repair manually

When a scheduled run fails, inspect the registered job and invoke it through the same scheduling path. This keeps the named task’s run count and last error useful.

```go
scheduler, err := forest.Resolve[*schedule.Scheduler](app.Container())
if err != nil { return err }
if err := scheduler.RunNow(ctx, "weekday-index"); err != nil { return err }
return c.OK(scheduler.List())
```

Restrict a manual repair endpoint to operators. If the task only enqueues work, success means the submissions finished. Monitor the queue as well to know when the search index caught up. For a periodic check that needs no calendar alignment, `s.Every("scan", 15*time.Minute, refresh)` expresses the interval directly.

## Choose a timing model

Use [schedule.New](/reference/schedule#New) for a named Go callback. Register it once during initialization, then start the scheduler with the same lifetime as the service.

| Task | Registration | Timing |
| --- | --- | --- |
| Publish a summary each weekday at 07:30 | `s.Cron("digest", "30 7 * * MON-FRI", fn)` | Calendar expression evaluated from the scheduler's clock |
| Refresh a cache periodically | `s.Every("refresh", 5*time.Minute, fn)` | First due one interval after registration |
| Warm up after startup | `s.After("warm", 10*time.Second, fn)` | One scheduled invocation |
| Process a particular record tomorrow | [EnqueueAt](/reference/queue#EnqueueAt) on a persistent queue | The deadline belongs to the job and can survive service replacement |

The scheduler keeps registrations in the process. Registering the same name again replaces that entry. Use names that make collisions unlikely, such as `reports.weekday-digest`. Rebuild the schedule on each startup.

## Check a weekday boundary without waiting

Save this as `calendar_test.go` and run `go test -v calendar_test.go`. Friday at 07:31 is deliberately one minute past the deadline. The next weekday invocation should fall on Monday morning.

```go
package example_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/schedule"
	"github.com/nuulabhq/goforest/workflow"
)

func TestWeekdayDigest(t *testing.T) {
	const spec = "30 7 * * MON-FRI"
	calendar, err := workflow.ParseCron(spec)
	if err != nil {
		t.Fatal(err)
	}
	friday := time.Date(2026, time.January, 2, 7, 31, 0, 0, time.UTC)
	monday := time.Date(2026, time.January, 5, 7, 30, 0, 0, time.UTC)
	if next := calendar.Next(friday); !next.Equal(monday) {
		t.Fatalf("next=%v", next)
	}

	s := schedule.New()
	offline := errors.New("source offline")
	err = s.Cron("digest", spec, func(context.Context) error {
		return offline
	}, schedule.WithoutOverlapping())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RunNow(t.Context(), "digest"); !errors.Is(err, offline) {
		t.Fatalf("manual execution: %v", err)
	}
	info := s.List()
	if len(info) != 1 || info[0].RunCount != 1 || info[0].LastError != offline.Error() {
		t.Fatalf("unexpected schedule: %+v", info)
	}
}
```

The scheduler logs the intentional failure. `RunNow` reports the task error to its caller and updates the same counters as automatic execution. You can test a task before calling `Start`. Change the callback to return `nil`, run it again and check that `LastError` clears. An empty error field describes the most recent result only.

## Avoid surprises in cron expressions

[ParseCron](/reference/workflow#ParseCron) reads minute, hour, day of month, month and day of week. Month and weekday names work alongside numeric values. The expression `0 8 1 * MON` means every Monday **and also** the first day of each month. A calendar date qualifies when either restricted day field matches. For the first Monday of each month, schedule Mondays and check the day number in the callback.

Check the deployment time zone against the calendar used in tests. If the business clock observes daylight saving transitions, test dates on either side of the transition. The `@every` form requires a Go duration of at least one second. `Scheduler.Every` accepts a positive duration directly. The scheduler scans for due work every 20 milliseconds, so a very short interval cannot guarantee precise execution.

## Keep the service responsive

Pass [WithoutOverlapping](/reference/schedule#WithoutOverlapping) when a second invocation should skip a tick while the first is still running. Skipped ticks do not accumulate as a backlog. `Pause` stops automatic dispatch, and `Resume` recalculates the next recurring deadline. Neither operation cancels the callback already in flight. `RunNow` can invoke a paused task, so protect administrative triggers deliberately.

The overlap flag belongs to one scheduler in one process. Three replicas registering the same schedule can start three jobs. A common design is to enqueue a [PostgreSQL job](/docs/ai-workflows-mcp/postgres-queues) with a unique key containing the report day and tenant. The handler can retry independently while the scheduled callback stays short.

## Wire startup and shutdown

Use `schedule.Module` in a Forest app to register the scheduler as a global provider. Configuration functions run during initialization. A registration error stops initialization. The module starts dispatch during bootstrap and calls `Stop` during destruction. Standalone callers should call `Start(ctx)` explicitly and give `Stop` a separate shutdown deadline.

For named [workflows](/docs/ai-workflows-mcp/workflows), `workflow.NewCron(engine)` schedules a registered definition by name. Provide a schedule ID, workflow name, expression and starting input to `Add`. Record run identifiers separately from the schedule name to investigate individual failures.

Run `go test -race ./schedule ./workflow -run 'Scheduler|Cron'`. Review the latest `List` snapshot along with the `schedule.<name>` tracing span when an expected publication is missing.
