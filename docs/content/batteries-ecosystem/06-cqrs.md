# Commands, queries and sagas

Process a trail closure as a typed command, update the public map through a domain event and read the resulting state through a query.

## Separate the decisions from the view

Changing a trail’s status requires an authorization decision, a state transition and a record of what changed. A map reader only needs the current status. Command Query Responsibility Segregation (CQRS) gives those operations different inputs and handlers. You can start with one database and introduce a separate read model when the map needs a different shape or update schedule.

Use the [CommandBus](/reference/cqrs#CommandBus) for requests to change something and the [QueryBus](/reference/cqrs#QueryBus) for reads. Each registered Go type has a handler. A command can return a useful result such as the new revision. A domain event tells subscribers what already happened. A saga listens for the event and can issue a follow-up command.

## Give the write and the read separate handlers

Use a command to request a change and a query to look up a result. Start with both using the same store. This lets a handler perform authorization and persistence without coupling the caller to a particular SQL or document driver.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest/cqrs"
)

type CloseTrail struct{ ID string }
type IsClosed struct{ ID string }

type Registry interface {
	CloseTrail(context.Context, string) error
	IsClosed(context.Context, string) (bool, error)
}

func Register(store Registry, commands *cqrs.CommandBus, queries *cqrs.QueryBus) {
	cqrs.RegisterCommand(commands, func(ctx context.Context, c CloseTrail) (string, error) {
		if err := store.CloseTrail(ctx, c.ID); err != nil {
			return "", err
		}
		return c.ID, nil
	})
	cqrs.RegisterQuery(queries, func(ctx context.Context, q IsClosed) (bool, error) {
		return store.IsClosed(ctx, q.ID)
	})
}
```

Register once at startup. Dispatch by Go type from the handler. The result type in the call has to match what you registered.

```go
id, err := cqrs.Execute[CloseTrail, string](ctx, commands, CloseTrail{ID: "cedar"})
if err != nil {
	return err
}
closed, err := cqrs.Ask[IsClosed, bool](ctx, queries, IsClosed{ID: id})
```

If the map later moves to its own store, a successful command only confirms the source record changed. A **projection** is the map’s copy of that state. The next example uses a saga to turn a domain event into a second command that updates the projection.

## Wire a small projection

The public map is a projection, a view of the changes relevant to readers. In `closure_test.go` below, the authoritative state and the projection are two in-memory maps. The test issues one command and verifies that a typed event updates the map before the query reads it. Run `go test -run '^TestClosureProjection$' -v`.

```go
package example_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nuulabhq/goforest/cqrs"
	"github.com/nuulabhq/goforest/events"
)

func TestClosureProjection(t *testing.T) {
	type CloseTrail struct{ ID string }
	type TrailClosed struct{ ID string }
	type UpdateMap struct{ ID string }
	type IsClosed struct{ ID string }
	ctx := context.Background()
	commands := cqrs.NewCommandBus()
	queries := cqrs.NewQueryBus()
	bus := events.New()
	sagas := cqrs.NewSagaBus(bus, commands)
	closed := map[string]bool{}
	visible := map[string]bool{}
	duplicate := errors.New("already closed")

	cqrs.RegisterCommand(commands, func(ctx context.Context, cmd CloseTrail) (string, error) {
		if closed[cmd.ID] {
			return "", duplicate
		}
		closed[cmd.ID] = true
		var aggregate cqrs.AggregateRoot
		aggregate.Record("trail.closed", TrailClosed{ID: cmd.ID})
		return cmd.ID, aggregate.Commit(ctx, bus)
	})
	cqrs.RegisterCommand(commands, func(_ context.Context, cmd UpdateMap) (bool, error) {
		visible[cmd.ID] = true
		return true, nil
	})
	stop := cqrs.OnSaga(sagas, "trail.closed",
		func(ctx context.Context, e TrailClosed, b *cqrs.CommandBus) error {
			_, err := cqrs.Execute[UpdateMap, bool](ctx, b, UpdateMap{ID: e.ID})
			return err
		})
	defer stop()
	cqrs.RegisterQuery(queries, func(_ context.Context, q IsClosed) (bool, error) {
		return visible[q.ID], nil
	})

	id, err := cqrs.Execute[CloseTrail, string](ctx, commands, CloseTrail{"cedar"})
	if err != nil || id != "cedar" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	shown, err := cqrs.Ask[IsClosed, bool](ctx, queries, IsClosed{id})
	if err != nil || !shown {
		t.Fatalf("map closed=%t err=%v", shown, err)
	}
	_, err = cqrs.Execute[CloseTrail, string](ctx, commands, CloseTrail{id})
	if !errors.Is(err, duplicate) {
		t.Fatalf("expected duplicate closure, got %v", err)
	}
}
```

Both maps are confined to a synchronous test. Use concurrency-safe repositories in a server. Remove the saga subscription to see why the two maps matter. The trail changes in the command handler, but the query will still report the old state.

## Follow a command through middleware

[RegisterCommand](/reference/cqrs#RegisterCommand) stores a handler under its input type. Registering another handler for that type replaces it. [Execute](/reference/cqrs#Execute) looks up the declared command type, applies the command middleware and checks the returned result against the requested type. The first middleware added with [CommandBus.Use](/reference/cqrs#CommandBus.Use) wraps the later ones. A command issued by a saga goes through that chain again.

Install query middleware separately. Keep request authorization and read filtering explicit in both paths. A `cqrs: no query handler registered` error can mean a caller used a pointer type while the handler accepts a value. A result-type error can happen after the handler performed its work. Check the write before retrying.

## Understand where delivery can fail

[AggregateRoot.Record](/reference/cqrs#AggregateRoot.Record) stages events in memory. [Commit](/reference/cqrs#AggregateRoot.Commit) with a bus drains the staged slice and emits each event in order. If one emission returns an error, subsequent events in that drained batch remain unpublished. Calling `Commit` again cannot recover them. A nil bus returns early and leaves the events staged.

The sample writes `closed` before publishing. A listener failure could therefore leave an authoritative closure without a matching map update. If events must survive process failure, write the change and an event record in the same database transaction, then process the stored events through a retryable worker. Give each projection an [idempotent update](/docs/reliability-standalone/idempotency).

## Register one shared bus

Import [events.Module](/reference/events#Module) alongside [cqrs.Module](/reference/cqrs#Module). The saga provider looks up the event bus and can create a private one if resolution fails. Publishing into another bus would bypass those subscriptions. [OnSaga](/reference/cqrs#OnSaga) uses the typed, synchronous [event subscription](/docs/batteries-ecosystem/events) and returns an unsubscribe function. Keep the event payload type consistent and avoid command chains that repeatedly emit their own trigger.

See the [e-commerce example](/examples/01_ecommerce) and run the repository test for middleware, projections and follow-up commands.

```bash
go test -count=1 -v ./cqrs -run '^TestCQRSCommandQueryBusAggregateAndSaga$'
```
