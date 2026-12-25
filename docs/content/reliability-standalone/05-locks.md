# Coordinate jobs with leases

Let one worker refresh an inventory snapshot at a time, stop work when a lease is lost and reject a late write after another worker takes over.

## Lock the resource being changed

Suppose several replicas receive a request to refresh the same SKU. Key the lock by SKU so different items can still run concurrently. Use the lease's context in every downstream call and pass its fencing token into the final write.

```go
package example

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/nuulabhq/goforest/lock"
)

type Inventory struct {
	Manager *lock.Manager
	DB      *sql.DB
	Read    func(context.Context, string) (int, error)
}

var ErrStale = errors.New("stale refresh or unknown SKU")

func (i Inventory) Refresh(ctx context.Context, sku string) error {
	if sku == "" {
		return errors.New("missing SKU")
	}
	return i.Manager.WithLock(ctx, "inventory:"+sku,
		func(active context.Context, lease *lock.Lease) error {
			n, err := i.Read(active, sku)
			if err != nil {
				return err
			}
			if err := active.Err(); err != nil {
				return err
			}
			result, err := i.DB.ExecContext(active,
				"UPDATE inventory SET count = $1, fence = $2 WHERE sku = $3 AND fence < $2",
				n, lease.FencingToken(), sku)
			if err != nil {
				return err
			}
			rows, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if rows != 1 {
				return ErrStale
			}
			return nil
		}, lock.WithTTL(15*time.Second), lock.WithWait(2*time.Second), lock.WithAutoRenew(true))
}
```

This PostgreSQL example assumes a unique SKU, one update per acquisition and a `BIGINT NOT NULL DEFAULT 0` column named `fence`. A fencing token is a sequence number attached to a lease. A later holder can store a higher number. The conditional update prevents an earlier holder from overwriting that newer result. The store issuing the sequence must preserve it across all workers and restarts.

## Pick a shared store

Use one SQL table for lease coordination. Initialize it in your schema setup and give every replica a manager backed by that table. The `true` argument selects PostgreSQL placeholders.

```go
store := lock.NewSQLStore(db, true)
if err := store.AutoMigrate(ctx); err != nil {
	return err
}
inventory := Inventory{Manager: lock.NewManager(store), DB: db, Read: supplier.Count}
return inventory.Refresh(ctx, sku)
```

The SQL store retains its row on release so the next acquisition can increase the fencing number. The Redis adapter increments a per-key counter. Preserve that counter as long as downstream writes rely on it. The memory store coordinates callers sharing one in-process instance. The PostgreSQL advisory adapter holds a database connection for the session lock and issues fencing numbers from a process-local counter. Use the table-backed store when different replicas must compare fencing numbers.

## Choose how long to wait

[Manager.Acquire](/reference/lock#Manager.Acquire) defaults to a 30-second TTL, no waiting and no automatic renewal. When `WithWait` is positive, retries start at 25 milliseconds by default and double to a 500-millisecond cap. Bound the whole operation with the caller's context too.

A busy key returns `lock.ErrNotAcquired`. Decide whether the caller can skip this refresh, requeue it or return a conflict. When automatic renewal is enabled, a watchdog attempts renewal every third of the TTL, with a minimum interval of ten milliseconds. A failed renewal cancels the active context with cause `lock.ErrLeaseLost`. Inspect `context.Cause(active)` while handling cancellation. A database or client that ignores the context can still finish late.

[WithLock](/reference/lock#Manager.WithLock) releases the lease on return using a separate five-second context. It discards the release error. Use `Acquire` and `lease.Release` directly if the caller must report that failure.

## Protect scheduled runs

Wrap the task once when registering the schedule. `WithoutOverlapping` adds a local check and uses the manager for cross-process exclusion when supplied.

```go
refresh := lock.WithoutOverlapping(manager, "nightly-inventory", refreshAll)
return scheduler.Every("inventory", 5*time.Minute, refresh)
```

A competing execution skips silently. After release another trigger can acquire the key again, including a late trigger from the same schedule period. Store a unique run identifier per period if duplicate runs within that interval would be harmful. See [scheduling](/docs/ai-workflows-mcp/scheduling).

## Check contention and reacquisition

Save as `lease_test.go` and run `go test -v lease_test.go`. No timer or external lock service is needed.

```go
package example_test

import (
	"errors"
	"testing"

	"github.com/nuulabhq/goforest/lock"
)

func TestInventoryLease(t *testing.T) {
	ctx := t.Context()
	store := lock.NewMemoryStore()
	first, err := lock.NewManager(store).Acquire(ctx, "inventory:pack")
	if err != nil {
		t.Fatal(err)
	}
	other := lock.NewManager(store)
	if _, err := other.Acquire(ctx, "inventory:pack"); !errors.Is(err, lock.ErrNotAcquired) {
		t.Fatalf("expected contention, got %v", err)
	}
	if err := first.Release(ctx); err != nil {
		t.Fatal(err)
	}
	next, err := other.Acquire(ctx, "inventory:pack")
	if err != nil {
		t.Fatal(err)
	}
	defer next.Release(ctx)
	if next.FencingToken() <= first.FencingToken() {
		t.Fatal("fencing number did not advance")
	}
}
```
