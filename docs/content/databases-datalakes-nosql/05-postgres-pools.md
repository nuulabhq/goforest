# Operate a PostgreSQL pool

Open a native pgx pool, share it between Forest repositories and raw SQL helpers, and diagnose requests waiting for connections.

## Decide who owns the pool

A process that opens eight connections per request can exhaust its database with a handful of concurrent clients. Open a single pool during application startup. Pass the pool or an engine wrapping it to long-lived services. Close it after requests and workers finish.

Forest offers two common paths. [db.Connect](/reference/db#Connect) builds and pings a native pgx pool, giving you access to pgx statistics and transaction helpers. [The SQL connection guide](/docs/databases-datalakes-nosql/connections) shows how to use `database/sql` with the same type of database. Pick one pool for a given workload unless isolation between workloads warrants a separate connection budget.

## Open a native pool and share it

```go
package example

import (
	"context"
	"time"

	"github.com/nuulabhq/goforest/db"
	"github.com/nuulabhq/goforest/orm"
)

type Data struct {
	Database *db.DB
	Engine   *orm.Engine
}

func OpenData(ctx context.Context, dsn string) (*Data, error) {
	start, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	database, err := db.Connect(start, db.Config{
		URL: dsn, MaxConns: 8, MinConns: 1,
		MaxConnLifetime: 30 * time.Minute, MaxConnIdleTime: 5 * time.Minute,
	})
	if err != nil {
		return nil, err
	}
	return &Data{Database: database, Engine: orm.NewPGX(database)}, nil
}

func (d *Data) Close() error { return d.Engine.Close() }

type PoolSample struct {
	Active, Idle, Maximum int32
	Waits                 int64
	AcquisitionTime       time.Duration
}

func (d *Data) Sample() PoolSample {
	s := d.Database.Pool().Stat()
	return PoolSample{
		Active: s.AcquiredConns(), Idle: s.IdleConns(), Maximum: s.MaxConns(),
		Waits: s.EmptyAcquireCount(), AcquisitionTime: s.AcquireDuration(),
	}
}

func (d *Data) DatabaseName(ctx context.Context) (string, error) {
	var name string
	err := d.Database.Q(ctx).QueryRow(ctx, "SELECT current_database()").Scan(&name)
	return name, err
}
```

`Connect` rejects an empty URL, parses the DSN, applies positive configuration overrides, builds the pool and pings it. A failed initial ping closes the new pool. Cancellation of the startup context after success leaves the pool available for future requests. The caller supplies its own context to each operation.

`NewPGX` wraps the same database. Closing that engine closes the underlying pool. The example exposes one shutdown method for the pair. [NewPGXPool](/reference/orm#NewPGXPool) and [WrapPool](/reference/db#WrapPool) also use the pool you pass in. Plan a single owner even when another package created it.

```mermaid
flowchart TD
    A[Open pool] --> B[Ping database]
    B --> C[Accept work]
    C --> D[Acquire connection]
    D --> E[Read or write]
    E --> F[Release connection]
    F --> C
    C -->|Shutdown| G[Drain requests]
    G --> H[Close pool]
```

A connection returns to the pool when the operation finishes. A transaction holds it through commit or rollback. An open set of rows can hold it until the rows are consumed or closed.

## Set a connection budget

Suppose the database allocation for your service is 64 connections. Reserve 16 for jobs and rollout overlap. Six web instances can use up to eight connections each. Include extra processes during a rolling deployment when choosing the number of instances. A separate reporting pool or a second connection to the same cluster consumes additional capacity.

| Setting | What to decide |
| --- | --- |
| `MaxConns` | Bound simultaneous database work per process. |
| `MinConns` | Keep some capacity warm when idle traffic is followed by bursts. |
| `MaxConnLifetime` | Choose how long to retain otherwise healthy connections. |
| `MaxConnIdleTime` | Decide how quickly unused connections should leave the pool. |

Zero values in these Forest fields leave the parsed pool configuration in force. Inspect `data.Database.Pool().Config()` for the effective settings. Avoid printing the full configuration because it may contain credentials.

## Trace a slow request

Sample the pool before and after a representative interval. `Active` and `Idle` describe current usage. `Waits` and `AcquisitionTime` are cumulative. Compare their changes over the interval. Acquisition duration includes successful acquisitions generally. It is not a percentile or the execution duration of a SQL statement.

When active connections stay at the maximum and waits rise, inspect long transactions and slow stream consumers. A [streaming export](/docs/orm-data/pagination) can hold a connection while each row is written to the destination. A helper that starts another transaction while holding the only connection can wait for itself. Before increasing the pool, inspect query plans and the time spent outside SQL while a transaction is open.

## Use the module lifecycle

For a Forest-managed application, register `db.Module(db.Config{URL: dsn, MaxConns: 8})` followed by `orm.Module()` and a feature with `orm.ForFeature[Trail]()`. The database module supplies `*db.DB` and closes it on destruction. This is an alternative to the standalone owner above.

The native `database.WithTx` helper makes its transaction available through `database.Q(txCtx)`. Nested calls reuse the active pgx transaction. [Engine.Transaction](/reference/orm#Engine.Transaction) instead uses an ORM transaction and nested savepoints. Pick a single approach within a unit of work. See [transaction propagation](/docs/orm-data/transactions) for how an incorrect context changes the connection handling.
