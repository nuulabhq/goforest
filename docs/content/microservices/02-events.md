# Publish events to subscribers

Publish an inventory change once and route it to multiple independent handlers with exact and wildcard subscriptions.

## Start with a fact that already happened

A receiving clerk records an inventory adjustment. The warehouse dashboard cares about every stock change. The replenishment service only acts when the stock level is low. Publish a fact such as `inventory.low` with the product, quantity and an application event ID. Give each subscriber a separate handler for its own work.

[OnEvent](/reference/microservice#OnEvent) appends handlers. All matching handlers run for each event. [Client.Emit](/reference/microservice#Client.Emit) returns a transport result. A nil error can mean that no subscriber matched, that work is still running, or that a subscriber failed. When the caller needs a definite business outcome before it proceeds, use [request and reply](/docs/microservices/request-reply).

## Connect a publisher and two subscribers

Put a stable event ID on the payload at the time of the stock change. The example routes low inventory to both demand planning and a dashboard. A normal change goes only to the dashboard. Keep the same payload shape across the `inventory.*` namespace.

```go
package example

import (
	"context"

	ms "github.com/nuulabhq/goforest/microservice"
)

type StockChange struct {
	EventID string `json:"event_id" validate:"required"`
	SKU     string `json:"sku" validate:"required"`
	Count   int    `json:"count"`
}

func Publish(ctx context.Context, client *ms.Client, item StockChange) error {
	topic := "inventory.changed"
	if item.Count < 5 {
		topic = "inventory.low"
	}
	return client.Emit(ctx, topic, item, ms.WithTimeout(0))
}

type Subscribers struct {
	Show    func(context.Context, StockChange) error
	Reorder func(context.Context, StockChange) error
}

func (s Subscribers) Register(server *ms.Server) {
	ms.OnEvent(server, "inventory.low", func(c *ms.MessageContext, item StockChange) error {
		return s.Reorder(c.Context(), item)
	})
	ms.OnEvent(server, "inventory.*", func(c *ms.MessageContext, item StockChange) error {
		return s.Show(c.Context(), item)
	})
}
```

Supply `Subscribers` as a handler object in `ms.ModuleOptions`. Use the same transport configuration as your publisher. To keep both in one process, create a shared bus and attach the server and client modules to the same application.

```go
bus := ms.NewMemoryTransport()
routes := Subscribers{Show: dashboard.Refresh, Reorder: planning.Schedule}
app := forest.New([]*forest.Module{
	ms.Module(ms.ModuleOptions{Transport: bus, Handlers: []any{routes}}),
	ms.ClientModule(ms.NewClient(bus.Client())),
})
```

Pass `Publish` a client resolved after bootstrap and a service context that remains valid through event processing. The memory example disables per-call timeouts because an immediate return would cancel the derived context used by its handlers. Bound the subscriber’s own database calls separately. A stock count of three selects both subscriptions. Handle the dashboard and planning updates independently. The publisher can return before either completes, and no downstream result is available to determine whether a purchase order was created.

When losing an event would leave stock permanently inconsistent, record the event alongside the inventory write in a [transactional outbox](/docs/reliability-standalone/outbox-inbox). Ensure the publisher waits for the delivery acknowledgement your system actually requires. An in-memory event handoff alone cannot survive a process exit.

## Choose the right wildcard

| Subscription | Matches | Misses |
| --- | --- | --- |
| `inventory.low` | Exactly `inventory.low` | `inventory.low.warning` |
| `inventory.*` | Any topic beginning with `inventory.` | `inventory` and `inventory2.low` |
| `*` | Every topic | None |

Matching is case-sensitive. A suffix like `*.low` has no special wildcard semantics. The framework matches against the topic in the message, then runs decoding and validation independently for every matching handler. A catch-all with a strict stock DTO will fail validation on unrelated events. Use a shared envelope or narrower subscriptions if topics have distinct schemas.

## Handle cancellation and shutdown deliberately

The memory transport launches a goroutine per emission. Subscribers to the same event run sequentially in registration order. Different emissions can run concurrently or finish out of order. Protect shared state and use a durable event ID, such as the test's `EventID`, when recording consumption across restarts.

An important detail is how long the context remains valid. With a positive call timeout, `Emit` cancels its derived context when the transport call returns. The in-memory transport passes that context to asynchronous work. The publisher and its verification test use `WithTimeout(0)` and a bounded parent context that stays alive through shutdown. This lets a handler use `MessageContext.Context()` for downstream calls. An HTTP request context may end as soon as the HTTP handler returns.

Stop publishers before closing the server. [MemoryTransport.Close](/reference/microservice#MemoryTransport.Close) waits for pending asynchronous events up to the supplied deadline. The paired memory client's `Close` alone does not drain events.

## Investigate missing work

When a subscriber returns an error, Forest continues to later matches. The first failure is tracked on the dispatch span and logged when a logger is configured. Add per-subscriber metrics to observe all failures. `WithRetries` does not add a retry loop to `Emit`. For delivery that must survive process loss, persist pending work and track completion in a queue or outbox.

```bash
go test ./microservice -run TestMemoryTransportRPCValidationErrorsGuardsAndWildcardEvents -v
```

See [guards and interceptors](/docs/microservices/service-pipeline) to trace each subscription's validation and permission checks.

## Check exact, prefix and catch-all subscriptions

Save `stock_events_test.go` and run `go test -v /path/to/stock_events_test.go` from the Forest checkout. A pending notification is represented by a count. The test closes the in-memory server before checking those counts, so it needs no arbitrary delay.

```go
package example_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	ms "github.com/nuulabhq/goforest/microservice"
)

func TestStockSubscriptions(t *testing.T) {
	type change struct {
		EventID string `json:"event_id" validate:"required"`
		SKU     string `json:"sku" validate:"required"`
		Count   int    `json:"count"`
	}
	bus := ms.NewMemoryTransport()
	server := ms.NewServer(bus)
	var replenishment, dashboard, audit atomic.Int32
	ms.OnEvent(server, "inventory.low", func(_ *ms.MessageContext, item change) error {
		if item.Count < 5 {
			replenishment.Add(1)
		}
		return nil
	})
	ms.OnEvent(server, "inventory.*", func(_ *ms.MessageContext, _ change) error {
		dashboard.Add(1)
		return nil
	})
	ms.OnEvent(server, "*", func(_ *ms.MessageContext, _ change) error {
		audit.Add(1)
		return nil
	})

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := server.Start(ctx); err != nil {
		t.Fatal(err)
	}
	client := ms.NewClient(bus.Client())
	defer client.Close()

	for _, item := range []struct {
		topic string
		event change
	}{
		{"inventory.low", change{"evt-1", "pack", 3}},
		{"inventory.bin.moved", change{"evt-2", "pack", 3}},
		{"returns.received", change{"evt-3", "pack", 1}},
	} {
		if err := client.Emit(ctx, item.topic, item.event, ms.WithTimeout(0)); err != nil {
			t.Fatal(err)
		}
	}
	if err := server.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if replenishment.Load() != 1 || dashboard.Load() != 2 || audit.Load() != 3 {
		t.Fatalf("replenishment=%d dashboard=%d audit=%d",
			replenishment.Load(), dashboard.Load(), audit.Load())
	}
}
```

`inventory.low` matches all three subscriptions. The nested topic `inventory.bin.moved` also begins with `inventory.`, so it reaches the dashboard and the audit handler. Only the audit handler receives `returns.received`. The shared payload works here because all three topics carry a stock change.
