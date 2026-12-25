# In-process events

Publish a trail closure to independent listeners, verify how failures propagate and drain asynchronous work before shutting down.

## Choose the boundary of an event

A ranger closes a trail. The database owns the closure, the map needs an updated view and an activity panel lists recent changes. The service can commit the update and emit one event carrying the park, trail and revision. Subscribers can then update their own views without the service knowing their implementations.

[events.New](/reference/events#New) creates a bus in one Go process. A listener only sees emissions made through that same instance while it is subscribed. There is no stored history for a subscriber that starts later. Use this bus when the underlying state remains recoverable, as with rebuilding a map from the database. A notification that must survive the process exiting needs durable storage or a queue with the delivery guarantees you require.

## Connect closures to the map

Create the bus once. Subscribe when the feature starts and retain the returned function so you can remove the listener independently. The map service receives a revision as well as a trail ID. It can ignore a replay of a revision it has already applied.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest/events"
)

type Closure struct {
	Trail    string
	Revision int
}

type Map interface {
	MarkClosed(context.Context, string, int) error
}

func WatchClosures(bus *events.Bus, m Map) func() {
	return events.OnTyped(bus, "trail.closed", func(ctx context.Context, c Closure) error {
		return m.MarkClosed(ctx, c.Trail, c.Revision)
	})
}

func Announce(ctx context.Context, bus *events.Bus, id string, rev int) error {
	return bus.Emit(ctx, "trail.closed", Closure{Trail: id, Revision: rev})
}
```

Wire the listener before the first publish. The deferred cleanup belongs in the function that owns the subscription's lifetime. Placing it inside `WatchClosures` would immediately unsubscribe the map.

```go
bus := events.New()
stop := WatchClosures(bus, parkMap)
defer stop()
if err := Announce(ctx, bus, "cedar", 4); err != nil {
	return fmt.Errorf("trail saved but map update failed: %w", err)
}
```

Call `Announce` after a successful save. A process exit between the save and the call can leave the map behind. If the update must survive a restart, [record delivery work with the write](/docs/reliability-standalone/outbox-inbox).

## Test delivery and failure together

Save the following in `closures_test.go` and run `go test -run '^TestClosureEvents$' -race`. The first listener reports a map refresh failure. The test checks that the second listener still runs and that the asynchronous activity listener receives its own copy of the event value.

```go
package example_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nuulabhq/goforest/events"
)

func TestClosureEvents(t *testing.T) {
	type Closure struct {
		Trail    string
		Revision int
	}
	ctx := context.Background()
	bus := events.New()
	failed := errors.New("map unavailable")
	var revisions []int
	activity := make(chan string, 1)

	stopMap := events.OnTyped(bus, "trail.closed",
		func(_ context.Context, c Closure) error {
			revisions = append(revisions, c.Revision)
			return failed
		})
	received := 0
	stopCount := bus.On("trail.*", func(context.Context, events.Event) error {
		received++
		return nil
	})
	defer stopCount()
	stopPanel := bus.OnAsync("trail.closed", func(_ context.Context, e events.Event) error {
		activity <- e.Payload.(Closure).Trail
		return nil
	})

	err := bus.Emit(ctx, "trail.closed", Closure{Trail: "Cedar", Revision: 4})
	if !errors.Is(err, failed) || received != 1 || len(revisions) != 1 || revisions[0] != 4 {
		t.Fatalf("err=%v received=%d revisions=%v", err, received, revisions)
	}
	bus.Wait()
	select {
	case name := <-activity:
		if name != "Cedar" {
			t.Fatal(name)
		}
	default:
		t.Fatal("missing panel update")
	}

	stopMap()
	stopPanel()
	if err := bus.Emit(ctx, "trail.closed", Closure{Trail: "Pine", Revision: 5}); err != nil {
		t.Fatal(err)
	}
	if received != 2 || len(revisions) != 1 {
		t.Fatal("unexpected subscriptions after removal")
	}
}
```

The count reaches two even though one listener failed and later unsubscribed. The activity channel has room for one message, which lets the listener finish before the test starts reading. With an unbuffered channel the listener would block on its send while `Wait` blocked on the listener.

## Match the subscription to the payload

| Subscription | Matches | Behavior |
| --- | --- | --- |
| [OnTyped](/reference/events#OnTyped) with `trail.closed` | This exact topic and a successful type assertion | Runs inline. A `*Closure` payload skips a listener expecting `Closure`. |
| [Bus.On](/reference/events#Bus.On) with `trail.*` | Any topic starting with `trail.`, including `trail.report.updated` | Receives the topic and payload. Check the payload type before using it on mixed topics. |
| [Bus.OnAsync](/reference/events#Bus.OnAsync) with `*` | Every topic on this bus | Launches a tracked goroutine. Handle errors inside the listener. |

Prefer an exported event type shared between publisher and subscriber. Independently declared Go types can have identical fields and still fail the assertion. Keep the payload small and treat it as immutable. Copies of a struct can still point at the same map, slice or object, so synchronize shared state or copy it before concurrent use.

## Handle partial success

[Bus.Emit](/reference/events#Bus.Emit) snapshots matching subscriptions and walks them in registration order. Each synchronous listener runs before the next one starts, and the caller receives the first synchronous error. An unsubscribe function removes a subscription from future snapshots. It cannot interrupt a listener in progress.

By the time a map refresh returns an error, the database may already contain the closure and the activity panel may already have displayed it. Retry just the failed projection where possible. If you replay the entire event, keep a last-applied revision per trail so subscribers can skip repeats. See [idempotency](/docs/reliability-standalone/idempotency) for the corresponding request-level pattern.

## Coordinate shutdown

Use [events.Module](/reference/events#Module) to supply a shared bus through dependency injection. Async listeners receive the emitting context. When that belongs to a finished request, its cancellation can end downstream calls early. Bound any work that you intentionally let outlive the request, and report its errors from the listener. Async dispatch starts a goroutine per matching listener, so plan a bounded worker queue if bursts can overwhelm a downstream service.

Stop producers before waiting. [Bus.OnModuleDestroy](/reference/events#Bus.OnModuleDestroy) waits for tracked listeners until its shutdown context ends. A timeout stops the wait, and the handler must cooperate with cancellation to stop its work. See [graceful shutdown](/docs/reliability-standalone/graceful-shutdown) and the [fleet telemetry example](/examples/20_fleet_iot_telemetry).

```bash
go test -count=1 -v ./events -run '^TestBusExactWildcardAndAsync$'
```
