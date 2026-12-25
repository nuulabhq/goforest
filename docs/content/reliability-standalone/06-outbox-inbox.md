# Deliver events with an outbox and inbox

Commit an order and its event in one transaction, publish it from a background relay and let each consumer recognize deliveries it has already handled.

## Save the business change and event together

A checkout process inserts an order and immediately publishes `order.created`. If the process exits between those actions, billing never hears about the order. Instead, insert a pending event through the same database transaction. A relay can recover it after the application restarts.

Assume PostgreSQL with an `orders` table containing a unique `id` and `total_cents`. Use [NewSQLStore](/reference/outbox#NewSQLStore) with `true` for PostgreSQL and create the outbox table through your migration process. The repository and outbox must refer to the same database.

```go
package example

import (
	"context"
	"database/sql"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/outbox"
)

type Order struct {
	ID         string `json:"id"`
	TotalCents int64  `json:"total_cents"`
}
type Orders struct {
	DB     *sql.DB
	Outbox *outbox.SQLStore
}

func (s Orders) Create(ctx context.Context, order Order) error {
	msg, err := outbox.NewMessage("order.created", order, outbox.WithKey(order.ID))
	if err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO orders (id,total_cents) VALUES ($1,$2)", order.ID, order.TotalCents); err != nil {
		return err
	}
	if err := s.Outbox.EnqueueTx(ctx, tx, msg); err != nil {
		return err
	}
	return tx.Commit()
}

func Delivery(store outbox.Store, publisher outbox.Publisher) *forest.Module {
	return outbox.Module(outbox.NewRelay(outbox.RelayConfig{
		Store: store, Publisher: publisher, BatchSize: 10,
	}))
}
```

`WithKey` attaches a business key for the publisher to use. Each new message also gets a distinct ID. Preserve the ID through the broker and reuse it on each delivery attempt. `EnqueueTx` uses the supplied transaction. Calling `store.Enqueue` here would perform a separate write using the database pool.

The transaction ends before publication starts. If the broker accepts a message and the relay exits before recording success, another relay can send that same ID after its lease expires.

```mermaid
flowchart TD
    T[SQL transaction] --> O[Order]
    T --> E[Outbox row]
    O --> C[Commit both]
    E --> C
    C --> R[Relay publishes]
    R --> I{New inbox ID?}
    I -->|Yes| H[Handle]
    I -->|No| D[Skip repeat]
```

## Start the relay

Initialize the SQL table before accepting orders. The example below performs setup once. A deployed service can perform the same schema change in a migration. Pass your broker implementation of `outbox.Publisher` to the delivery module.

```go
store := outbox.NewSQLStore(db, true)
if err := store.AutoMigrate(ctx); err != nil {
	return err
}
orders := Orders{DB: db, Outbox: store}
app := forest.New([]*forest.Module{orderRoutes(orders), Delivery(store, publisher)})
return app.ListenContext(ctx, ":8080")
```

[Module](/reference/outbox#Module) starts the relay during bootstrap and stops it during shutdown. It can also run in a [standalone worker](/docs/reliability-standalone/standalone-jobs) using the same SQL store. The default memory store is process-local.

By default a relay polls every 250 milliseconds, claims up to 50 messages and leases them for 30 seconds. This application reduces the batch to ten. Publishing inside a batch is sequential, so allow time for the whole batch before its lease expires. PostgreSQL claims use `FOR UPDATE SKIP LOCKED`. A crashed relay's unfinished claims become eligible again after lease expiry.

A failed publish schedules another attempt. The delays start at 500 milliseconds and double up to a minute. Messages default to five attempts. Monitor `OnDeadLetter`, inspect `ListDead`, correct the cause and use `ReplayDead` deliberately. A successful `ProcessOnce` call can include failed deliveries. Its count includes only messages successfully marked published. Instrument publisher errors and store operations as well.

## Recognize repeated deliveries

A relay can publish successfully and stop before recording completion. Give each logical consumer a stable name and pass the unchanged event ID into [Inbox.ProcessOnce](/reference/outbox#Inbox.ProcessOnce). Initialize the inbox table separately with `NewSQLInboxStore(db, true).AutoMigrate(ctx)`.

```go
inbox := outbox.NewInbox(outbox.NewSQLInboxStore(db, true))
processed, err := inbox.ProcessOnce(ctx, "billing", msg.ID, func(ctx context.Context) error {
	return billing.IssueInvoice(ctx, msg.ID, msg.Payload)
})
```

A successful first call returns `true, nil`. The same ID for the same consumer returns `false, nil`. A different consumer can still process it. A returned callback error causes the inbox to attempt to delete the reservation. Recording the inbox entry and running the callback are separate operations. A crash after the reservation can leave it behind. Keep a unique event identifier on the invoice and reconcile incomplete work before retrying.

## Verify replay behavior

Save as `delivery_test.go` and run `go test -v delivery_test.go`. The test publishes through a local callback and deliberately delivers the same message to billing twice.

```go
package example_test

import (
	"context"
	"testing"

	"github.com/nuulabhq/goforest/outbox"
)

func TestOrderDelivery(t *testing.T) {
	store := outbox.NewMemoryStore()
	msg, err := outbox.NewMessage("order.created", map[string]string{"id": "42"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Enqueue(t.Context(), msg); err != nil {
		t.Fatal(err)
	}
	inbox := outbox.NewInbox(nil)
	invoices := 0
	relay := outbox.NewRelay(outbox.RelayConfig{
		Store: store,
		Publisher: outbox.PublisherFunc(func(ctx context.Context, event *outbox.Message) error {
			for i := 0; i < 2; i++ {
				_, err := inbox.ProcessOnce(ctx, "billing", event.ID, func(context.Context) error {
					invoices++
					return nil
				})
				if err != nil {
					return err
				}
			}
			return nil
		}),
	})
	n, err := relay.ProcessOnce(t.Context())
	if err != nil || n != 1 || invoices != 1 {
		t.Fatalf("published=%d invoices=%d err=%v", n, invoices, err)
	}
}
```
