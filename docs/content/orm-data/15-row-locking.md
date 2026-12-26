# Lock a row while reserving capacity

Serialize two competing reservations for the last permit and keep the capacity update and reservation insert in one transaction.

## Choose a short critical section

A campsite has one space left. Two visitors submit their reservations simultaneously. Each request must act on the current capacity and create a corresponding reservation only if a space remains. Use [ForUpdate](/reference/orm#QueryBuilder.ForUpdate) during a short transaction on a database that implements the generated lock clause.

For a single numeric change, a conditional update can be simpler. For a person editing a page, use a [revision check](/docs/orm-data/optimistic-locking) so the database connection remains free while the person thinks. Here the booking service needs a locked row while evaluating its rules and writing a second table.

## Reserve the last space

The following PostgreSQL example expects both tables to be migrated. A unique request key protects the local record from duplicate insertion. Generate it once for a reservation attempt and preserve it through retries.

```go
package example

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/orm"
)

var ErrSoldOut = errors.New("no spaces remain")

type Campsite struct {
	orm.Model
	Remaining int64 `orm:"notNull" validate:"gte=0"`
}

type Reservation struct {
	orm.Model
	CampsiteID int64  `orm:"notNull,index,fk:campsites(id)"`
	RequestKey string `orm:"unique,notNull"`
}

func Reserve(ctx context.Context, engine *orm.Engine, siteID int64, key string) (*Reservation, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, errors.New("missing request key")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	sites := orm.NewRepository[Campsite](engine)
	reservations := orm.NewRepository[Reservation](engine)
	booking := Reservation{CampsiteID: siteID, RequestKey: key}
	err := engine.Transaction(ctx, func(tx context.Context) error {
		site, err := sites.Query().WhereEq("id", siteID).ForUpdate().First(tx)
		if err != nil {
			return err
		}
		if site.Remaining < 1 {
			return ErrSoldOut
		}
		site.Remaining--
		if err := sites.Update(tx, site); err != nil {
			return err
		}
		return reservations.Create(tx, &booking)
	})
	if err != nil {
		return nil, err
	}
	return &booking, nil
}
```

[First](/reference/orm#QueryBuilder.First) adds a limit of one. With PostgreSQL, the selection ends in `LIMIT $2 FOR UPDATE`. Forest sends it through the active transaction because the function uses `tx`. It then sends both writes to that same transaction. A failure while creating the reservation causes the transaction to roll back, undoing the decrement.

## Walk through the competing requests

```mermaid
sequenceDiagram
    participant A as Guest A
    participant DB as Campsite
    participant B as Guest B
    A->>DB: Lock row
    DB-->>A: 1 left
    B->>DB: Request lock
    Note over B: Waiting
    A->>DB: Reserve and commit
    DB-->>B: 0 left
    B->>DB: Roll back
```

With PostgreSQL's read-committed behavior and two distinct keys, the first transaction locks the site and reads one remaining space. The second waits for the same row. Once the first transaction commits, the second sees zero and returns `ErrSoldOut`. If the first rolls back, the second can instead see the original capacity. With another isolation level the database can report a serialization failure. Handle that separately from a sold-out decision.

To verify your configuration, seed one space and issue two concurrent calls from separate goroutines with a bounded context. Record both results. Read the site and reservations from the primary after both complete. Assert one successful reservation, one unavailable result and a final capacity of zero. Provision at least two pool connections so the test actually exercises database contention.

## Make retries explicit

A unique key prevents duplicate rows, but it cannot reconstruct a response lost after commit. On an uncertain outcome, query the original reservation by its key, constrained to the authorized account and site. If the same request already succeeded, return that reservation. Avoid issuing a second decrement under a new identifier.

When a transaction locks several sites, acquire them in a stable ID order across all code paths. Put a deadline around the entire attempt and check driver errors before deciding whether to retry. Payment calls, email and slow external checks belong outside the lock window.

## Diagnose locks that appear ineffective

- Passing the original request context to `First` loses the transaction. The independent connection can release its lock before your write.
- In Forest v0.7.0, `ForUpdate` fetches rows from the primary and bypasses the query cache. On v0.6.1, use the transaction context and omit `Cache` to ensure the database receives the lock request.
- `ForUpdate` appends SQL. It does not test driver support, start a transaction or provide a universal substitute on SQLite and HTTP query engines.
- Calling `Count` on a locking builder uses the count path, which omits the lock clause. Fetch the actual row you intend to change.

See [transactions and savepoints](/docs/orm-data/transactions) for related failure cases and [pool sizing](/docs/databases-datalakes-nosql/postgres-pools) for tuning concurrent requests.
