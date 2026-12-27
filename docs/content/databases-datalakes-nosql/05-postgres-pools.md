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

## Prepare for a burst

In the checkout after v0.8.0, set `MinIdleConns` to ask pgx to maintain idle capacity within your connection budget. `MinConns` counts both busy and idle connections. Both targets can dip while the pool replenishes. If the first requests after a rollout cannot afford a new connection, set `WaitForMinConns: true`. Startup then waits for the larger of the two minimums. Bound it with a deadline and leave room for both versions during a rollout. The default startup check is a single ping.

For example, try `MaxConns: 8, MinIdleConns: 2, WaitForMinConns: true` in `OpenData`. If many connections open at once, a `MaxConnLifetimeJitter` of one minute spreads their retirement across the minute after their configured lifetime. These settings change when connections open and close. For writes, also time the commit and check disk and lock waits. Increasing the pool size can increase contention.

Two settings help when a quiet period precedes a burst. `HealthCheckPeriod` sets how often pgx checks the idle pool and replenishes minimums. `PingTimeout` bounds each liveness ping when pgx borrows an idle connection. For example, if the request has 150 ms and healthy pings consistently take under 5 ms, test a 25 ms ping timeout. That leaves time to try another connection if the first one stalls. A timeout too close to normal network latency can discard healthy connections. Keep the request deadline even when you set a ping timeout.

## Pipeline concurrent single-row reads

When many callers run the same indexed read with different keys, try [db.NewLookup](/reference/db#NewLookup) from the checkout after v0.8.0. It sends ready queries together without waiting to fill a batch. Each call executes its own statement and waits for its own PostgreSQL synchronization point. Equal keys still perform separate reads. No result cache or shared transaction is involved.

```go
// Requires Forest after v0.8.0.
package example

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nuulabhq/goforest/db"
)

// Create once during startup. The trails table has an integer primary key
// and a non-null text column named label.
func TrailLabels(database *db.DB) (*db.Lookup[int, string], error) {
	return db.NewLookup[int](database,
		"SELECT label FROM trails WHERE id = $1",
		pgx.RowTo[string],
		db.LookupConfig{Workers: 2, BatchSize: 8, QueueSize: 16, Timeout: time.Second},
	)
}

func ReadLabel(ctx context.Context, labels *db.Lookup[int, string], id int) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	return labels.Get(ctx, id)
}
```

Share one lookup across handlers and call `labels.Close()` during shutdown before closing the pool. The defaults allow up to four workers within the pool maximum, 16 queries per flush and five seconds per group. Each worker borrows one connection while working. Budget for all active lookups and leave capacity for writes.

- Use a fixed read-only statement, an immutable key and a server supporting prepared statements. Return exactly one row. Check `errors.Is(err, pgx.ErrNoRows)` for missing records and `pgx.ErrTooManyRows` for an unexpected match. Row readers must be concurrency-safe and copy borrowed data.
- Outside a transaction, workers use a shared context to acquire connections. Caller cancellation ends that caller's wait. When all callers leave a group still waiting for a pool connection, the worker cancels the acquisition. Once the worker has a connection, an already submitted read can still finish. Connection hooks and tracers cannot rely on caller-specific context values.
- For tenant-specific session settings or row-level security that relies on transaction state, use `database.WithTx` and pass its context to `Get`. It queries that transaction directly. A context from a different pool yields `db.ErrTransactionMismatch`. For writes and multi-row results use `database.Q(ctx)`.
- Compare requests per second, pool waits and p99 latency with direct `QueryRow` at the same concurrency. A slow query can delay later results in its group. Reduce the batch size or use direct reads if latency matters more than throughput.

### Limit the backlog

`QueueSize` defaults to `Workers * BatchSize`. The example allows 16 waiting jobs in addition to the two groups already being processed. With a full queue, `Get` waits for space up to the caller's deadline. The worker's `Timeout` starts after dequeue, so set a deadline on the request to bound the whole operation.

To shed excess work during a spike, call `labels.TryGet(ctx, id)`. If `errors.Is(err, db.ErrLookupBusy)`, the lookup rejected the request before sending SQL. Count that rejection and return a temporary failure such as HTTP 503. Retrying immediately through the same pool can prolong saturation. An accepted call waits for its result. Both methods bypass the queue inside `WithTx`.

When comparing queue settings, report rejected requests alongside successful requests per second and p99 latency. Try halving the batch size at the same pool limit first. Increase workers only if the database and connection budget have headroom.

## Trace a slow request

Sample the pool before and after a representative interval. `Active` and `Idle` describe current usage. `Waits` and `AcquisitionTime` are cumulative. Compare their changes over the interval. Acquisition duration includes successful acquisitions generally. It is not a percentile or the execution duration of a SQL statement.

When active connections stay at the maximum and waits rise, inspect long transactions and slow stream consumers. A [streaming export](/docs/orm-data/pagination) can hold a connection while each row is written to the destination. A helper that starts another transaction while holding the only connection can wait for itself. Before increasing the pool, inspect query plans and the time spent outside SQL while a transaction is open.

## Use the module lifecycle

For a Forest-managed application, register `db.Module(db.Config{URL: dsn, MaxConns: 8})` followed by `orm.Module()` and a feature with `orm.ForFeature[Trail]()`. The database module supplies `*db.DB` and closes it on destruction. This is an alternative to the standalone owner above.

The native `database.WithTx` helper makes its transaction available through `database.Q(txCtx)`. Nested calls reuse the active pgx transaction. [Engine.Transaction](/reference/orm#Engine.Transaction) instead uses an ORM transaction and nested savepoints. Pick a single approach within a unit of work. See [transaction propagation](/docs/orm-data/transactions) for how an incorrect context changes the connection handling.
