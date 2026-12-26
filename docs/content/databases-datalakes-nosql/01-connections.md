# Connect a SQL database

Connect Forest to PostgreSQL, choose a driver and dialect for MySQL or SQLite, and check database connectivity before accepting requests.

## Identify the three moving parts

A dialect knows how to quote identifiers, generate placeholders and construct SQL. A driver knows how to talk to the database. A connection pool owns open connections, limits and lifetimes. Selecting `postgres` in [DialectFor](/reference/orm#DialectFor) completes the first step. It leaves the driver and pool up to the application.

| Starting point | Use | What to supply |
| --- | --- | --- |
| An existing `*sql.DB` | [NewSQL](/reference/orm#NewSQL) | The pool and its explicit dialect |
| An existing `*pgxpool.Pool` | [NewPGXPool](/reference/orm#NewPGXPool) | The PostgreSQL pool |
| A registered driver whose name Forest recognizes | [OpenSQL](/reference/orm#OpenSQL) | The registered driver name and a DSN |
| A remote SQL API over HTTP | [Warehouse executors](/docs/databases-datalakes-nosql/warehouses) | The endpoint and service-specific connection settings |

`OpenSQL` first resolves the dialect and then passes the **original** driver name to `sql.Open`. For example, `neon` maps to PostgreSQL syntax. It does not register a Go driver under the name `neon`. When in doubt, print `sql.Drivers()` in the application binary.

## Give startup responsibility for connectivity

This function opens a PostgreSQL pool using the standard library, checks connectivity and returns an ORM engine ready for the application. Place it in the application composition code. Do not open a pool per request. The blank import registers the driver in this binary.

```go
package example

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/nuulabhq/goforest/orm"
)

func OpenCatalog(ctx context.Context, dsn string) (*orm.Engine, error) {
	if dsn == "" {
		return nil, errors.New("catalog database URL is missing")
	}
	pool, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("open catalog: %w", err)
	}
	pool.SetMaxOpenConns(8)
	pool.SetMaxIdleConns(2)
	pool.SetConnMaxLifetime(20 * time.Minute)
	pool.SetConnMaxIdleTime(5 * time.Minute)
	check, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := pool.PingContext(check); err != nil {
		_ = pool.Close()
		return nil, fmt.Errorf("reach catalog: %w", err)
	}
	return orm.NewSQL(pool, orm.PostgresDialect{}), nil
}
```

The deadline applies to the initial ping. Each request needs its own context when performing database work. An empty DSN fails explicitly, so a missing configuration variable cannot quietly select a driver's local defaults. Supply the DSN through application configuration and keep it out of logs.

## Inject a typed repository

After calling `OpenCatalog` successfully, pass its result as `engine` to the ORM module. The following assembly assumes the [catalog model and service](/docs/orm-data/crud) are in scope.

```go
app := forest.New([]*forest.Module{
    orm.Module(orm.ModuleOptions{Engine:engine}),
    forest.NewModule("catalog").Providers(
        orm.ForFeature[Trail](),
        forest.Provider(NewCatalog),
    ),
})
```

At shutdown the ORM module closes the supplied engine, which closes its SQL pool. A standalone worker that owns the engine instead should call `defer engine.Close()` after checking the constructor error. For native pgx pool statistics and transactions through `db.DB`, see [PostgreSQL pools](/docs/databases-datalakes-nosql/postgres-pools).

## Diagnose a startup error

An unrecognized driver error means the binary did not register the given name. An unknown dialect error originates in the Forest registry. A ping failure happens later, after a driver was selected. Check the destination, database name and configured identity at that stage. If the pool opens successfully but the first request fails, test the actual table and permissions as described below.

## Configure and check a PostgreSQL pool

Here is a complete test you can run locally without a server. Save `pool_test.go` and run `go test -v pool_test.go` in the Forest checkout or a module with the pgx driver. It checks the lazy connection path. Set `FOREST_TEST_DSN` to an isolated PostgreSQL database to include a round trip.

```go
package example_test

import (
    "context"
    "database/sql"
    "os"
    "testing"
    "time"

    _ "github.com/jackc/pgx/v5/stdlib"
    "github.com/nuulabhq/goforest/orm"
)

func TestPostgresPool(t *testing.T) {
    dsn := os.Getenv("FOREST_TEST_DSN")
    pool, err := sql.Open("pgx", dsn)
    if err != nil { t.Fatal(err) }
    defer pool.Close()
    pool.SetMaxOpenConns(8)
    pool.SetMaxIdleConns(2)
    pool.SetConnMaxLifetime(20 * time.Minute)
    engine := orm.NewSQL(pool, orm.PostgresDialect{})
    if engine.Dialect().Placeholder(2) != "$2" { t.Fatal("unexpected dialect") }
    if dsn == "" {
        t.Log("Pool configured. No live query requested.")
        return
    }
    ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
    defer cancel()
    if err := pool.PingContext(ctx); err != nil { t.Fatal(err) }
    var value int
    if err := pool.QueryRowContext(ctx, "SELECT 1").Scan(&value); err != nil {
        t.Fatal(err)
    }
    if value != 1 { t.Fatal(value) }
}
```

Copy the setup into the part of the application that owns the pool. Replace the optional branch with a required check if this database is essential for readiness. The sample limits are illustrative. If each of ten service replicas can open eight connections, the service alone can ask for eighty. Reserve space for migrations and other clients. Check `pool.Stats().WaitCount` and `WaitDuration` before raising limits.

## Verify the service path

A successful ping establishes connectivity. Check a projected read from the table the application actually uses, with the account it will run under. Use [schema contracts](/docs/compatibility/schema-contracts) to distinguish a missing column from a missing connection. For a write service, rehearse a transaction in a disposable database and prove rollback by looking up the row afterward.

## Shut down in the right order

Stop accepting requests, let workers drain and close the pool once from its owner. A repository sharing the application pool should never close it after a single request. If a lookup succeeds intermittently after deployment, inspect [replica routing](/docs/orm-data/transactions) and check whether all instances point at the intended database.
