# Transactions, savepoints and replicas

Keep a booking and its capacity check on the same connection. See how losing one context argument can send a read to a replica.

## Make the consistency boundary explicit

A trail can have one permit left. Two simultaneous requests could both see it and both decide to book. Put the capacity change and booking insert inside one [Transaction](/reference/orm#Engine.Transaction). Enforce availability in the write itself, for example with a conditional update that only succeeds when capacity is positive. Check the number of affected rows. A transaction alone cannot turn an earlier stale application decision into a valid booking.

Forest begins the transaction on the primary executor. It passes the active transaction into the callback through a derived Go context. Repositories find it by inspecting that context. A helper that receives the original request context instead still compiles and can read from another connection.

## Book with a conditional update

Suppose PostgreSQL stores `permits(id, remaining)` and the `bookings` table below. A conditional statement avoids reading the counter into Go and writing back a potentially stale number. The first write changes exactly one permit if it exists and has remaining capacity. The second records the reservation, using the same transaction context.

```go
package example

import (
	"context"
	"errors"

	"github.com/nuulabhq/goforest/orm"
)

var ErrUnavailable = errors.New("permit unavailable")

type Booking struct {
	orm.Model
	PermitID  int64  `orm:"index,notNull,fk:permits(id)"`
	RequestID string `orm:"unique,notNull" validate:"required"`
}

func Book(ctx context.Context, engine *orm.Engine, permitID int64, requestID string) (*Booking, error) {
	bookings := orm.NewRepository[Booking](engine)
	row := Booking{PermitID: permitID, RequestID: requestID}
	err := engine.Transaction(ctx, func(tx context.Context) error {
		result, err := engine.Exec(tx,
			"UPDATE permits SET remaining = remaining - 1 WHERE id = $1 AND remaining > 0",
			permitID)
		if err != nil {
			return err
		}
		if result.RowsAffected != 1 {
			return ErrUnavailable
		}
		return bookings.Create(tx, &row)
	})
	if err != nil {
		return nil, err
	}
	return &row, nil
}
```

[Engine.Exec](/reference/orm#Engine.Exec) passes the statement to the executor without rewriting `?` to a dialect placeholder. The example uses PostgreSQL's `$1`. If the decrement affects zero rows, this operation deliberately returns the same unavailable error for a nonexistent and a sold-out permit. If the booking fails validation or the request ID already exists, the decrement rolls back.

Use a transaction for operations that must succeed together. When the decision needs additional checks against a current record, [lock that row](/docs/orm-data/row-locking) before calculating the change. Keep payment and notification calls out of the database callback.

## Propagate one transaction boundary

A service can pass `tx` to a helper such as `savePaymentReference(tx, bookings, row.ID)`. The helper performs work through the same engine and returns an error. It does not have to accept a concrete driver transaction. Use the original context again only after the outer operation returns.

Keep repositories on the same engine within a transaction. In Forest v0.7.0, a read, write or nested transaction on a different engine returns `orm.ErrTransactionMismatch` before sending SQL. Returning that error from the outer callback rolls back earlier work. For a second database, use an explicit delivery and reconciliation step with a stable operation ID.

With [db.DB.WithTx](/reference/db#DB.WithTx) and a pgx-backed ORM engine, Forest v0.7.0 shares the transaction through `database.Q(tx)` on the same connection pool. An inner `engine.Transaction` uses a savepoint. An inner `database.WithTx` reuses the active transaction without adding a savepoint. A raw call through a different pool reports `db.ErrTransactionMismatch`. For `QueryRow`, check the error from `Scan`.

**Using v0.6.1?** Keep one engine and one transaction API for the whole operation. That release can route a second engine's operation into the original transaction, and mixing the pgx and ORM transaction helpers can open another connection. Disable query caching on transaction-bound reads.

## Catch an accidental replica read

Save `routing_test.go`, then run `go test -v routing_test.go` in a module using Forest. The primary and replica record which object received each call. No SQL server is required.

```go
package example_test

import (
    "context"
    "reflect"
    "testing"

    "github.com/nuulabhq/goforest/datalake"
    "github.com/nuulabhq/goforest/orm"
)

type Permit struct { ID int64 `orm:"primaryKey"` }

type database struct {
    orm.Executor
    name string
    events *[]string
}

func (d *database) record(action string) {
    *d.events = append(*d.events, d.name+" "+action)
}
func (d *database) Query(context.Context, string, ...any) (orm.Rows, error) {
    d.record("read")
    return datalake.NewResultSet([]string{"id"}, nil), nil
}
func (d *database) Begin(context.Context) (orm.TxExecutor, error) {
    d.record("begin")
    return d, nil
}
func (d *database) Commit(context.Context) error { d.record("commit"); return nil }
func (d *database) Rollback(context.Context) error { d.record("rollback"); return nil }

func TestBookingReads(t *testing.T) {
    var events []string
    primary := &database{name: "primary", events: &events}
    replica := &database{name: "replica", events: &events}
    db := orm.New(primary, orm.PostgresDialect{}, orm.WithReadReplicas(replica))
    ctx := t.Context()
    read := func(c context.Context) error {
        _, err := orm.Query[Permit](db).All(c)
        return err
    }
    if err := read(ctx); err != nil { t.Fatal(err) }
    err := db.Transaction(ctx, func(txCtx context.Context) error {
        return read(txCtx)
    })
    if err != nil { t.Fatal(err) }
    want := []string{"replica read", "primary begin", "primary read", "primary commit"}
    if !reflect.DeepEqual(events, want) { t.Fatal(events) }
}
```

Replace `read(txCtx)` with `read(ctx)`. The second read now reaches the replica. The test detects this even when both return identical data. With multiple [read replicas](/reference/orm#WithReadReplicas), reads outside the transaction rotate among them. After commit a new request may still observe lag. For an immediate confirmation, return the booking created by the transaction or explicitly read from a primary-only engine.

## Keep a partial failure local

A second call to `Transaction` using the transaction context creates a savepoint. If the inner function returns an error, Forest attempts to roll back to that savepoint and returns the error. The outer callback decides whether to continue. Propagate an error when the booking would be invalid without the failed operation. Only handle it locally for genuinely optional work. Check that the chosen driver supports savepoints before relying on them.

## Reconcile uncertain outcomes

A callback error triggers rollback. A commit error deserves separate investigation because the database may have committed before the caller lost the connection. Store a unique operation ID alongside the booking. On retry, look up that ID before attempting another change. For email or queue publication, record an [outbox](/reference/outbox) entry inside the same database transaction and perform delivery after commit. The package tests `go test ./orm -run 'TestReadReplicas|TestCursorPagination' -v` exercise the routing and savepoint paths.
