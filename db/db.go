// Package db provides PostgreSQL connection pooling, transaction-in-context
// propagation, ordered SQL migrations, and a NestJS-style DBModule for Forest.
package db

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nuulabhq/goforest"
)

// Config configures the PostgreSQL connection pool.
type Config struct {
	URL          string
	MaxConns     int32
	MinConns     int32
	MinIdleConns int32 // target idle capacity within MaxConns
	// WaitForMinConns waits for the larger of the two minimums at startup.
	// Set a deadline on the Connect context to bound the wait.
	WaitForMinConns       bool
	MaxConnLifetime       time.Duration
	MaxConnLifetimeJitter time.Duration // spread connection retirement after MaxConnLifetime
	MaxConnIdleTime       time.Duration
	HealthCheckPeriod     time.Duration // interval between idle pool checks
	PingTimeout           time.Duration // timeout per idle connection ping during acquisition
	// Migrations are automatically applied on OnModuleInit when AutoMigrate is true.
	Migrations  []Migration
	AutoMigrate bool
}

// Migration is a single ordered SQL schema migration.
type Migration struct {
	Version int
	Name    string
	UpSQL   string
	DownSQL string
}

// Querier is satisfied by both *pgxpool.Pool and pgx.Tx so repositories work
// seamlessly inside or outside a transaction.
type Querier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type txCtxKey struct{}

type poolTransaction struct {
	pool *pgxpool.Pool
	tx   pgx.Tx
}

// ErrTransactionMismatch indicates that a WithTx context was used with a different pool.
var ErrTransactionMismatch = errors.New("db: transaction belongs to another connection pool")

// Q returns a Querier, so report a pool mismatch in the same place as a
// driver error. For QueryRow this includes deferring the error to Scan.
type rejectedTransaction struct{}

func (rejectedTransaction) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, ErrTransactionMismatch
}
func (rejectedTransaction) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, ErrTransactionMismatch
}
func (q rejectedTransaction) QueryRow(context.Context, string, ...any) pgx.Row { return q }
func (rejectedTransaction) Scan(...any) error                                  { return ErrTransactionMismatch }

// DB wraps a *pgxpool.Pool with transaction propagation and migration support.
type DB struct {
	pool *pgxpool.Pool
	cfg  Config
}

// Connect opens and pings a PostgreSQL connection pool.
func Connect(ctx context.Context, cfg Config) (*DB, error) {
	if cfg.URL == "" {
		return nil, errors.New("db: Config.URL is required")
	}
	poolCfg, err := pgxpool.ParseConfig(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("db: parse config: %w", err)
	}
	if cfg.MaxConns > 0 {
		poolCfg.MaxConns = cfg.MaxConns
	}
	if cfg.MinConns > 0 {
		poolCfg.MinConns = cfg.MinConns
	}
	if cfg.MinIdleConns < 0 || cfg.MaxConnLifetimeJitter < 0 || cfg.HealthCheckPeriod < 0 || cfg.PingTimeout < 0 {
		return nil, errors.New("db: negative idle minimum, lifetime jitter, health check period or ping timeout")
	}
	if cfg.MinIdleConns > 0 {
		poolCfg.MinIdleConns = cfg.MinIdleConns
	}
	// pgx uses the effective minimum to size its startup work queue,
	// including values supplied by the DSN.
	if poolCfg.MinConns < 0 || poolCfg.MinIdleConns < 0 {
		return nil, errors.New("db: negative pool minimum")
	}
	minimum := max(poolCfg.MinConns, poolCfg.MinIdleConns)
	if (cfg.WaitForMinConns || poolCfg.MinIdleConns > 0) && minimum > poolCfg.MaxConns {
		return nil, errors.New("db: minimum connections exceed pool maximum")
	}
	if cfg.MaxConnLifetimeJitter > 0 {
		poolCfg.MaxConnLifetimeJitter = cfg.MaxConnLifetimeJitter
	}
	if cfg.MaxConnLifetime > 0 {
		poolCfg.MaxConnLifetime = cfg.MaxConnLifetime
	}
	if cfg.MaxConnIdleTime > 0 {
		poolCfg.MaxConnIdleTime = cfg.MaxConnIdleTime
	}
	if cfg.HealthCheckPeriod > 0 {
		poolCfg.HealthCheckPeriod = cfg.HealthCheckPeriod
	}
	if cfg.PingTimeout > 0 {
		poolCfg.PingTimeout = cfg.PingTimeout
	}
	if poolCfg.MaxConnLifetimeJitter < 0 || poolCfg.PingTimeout < 0 {
		return nil, errors.New("db: negative connection jitter or ping timeout")
	}
	// A zero period in the DSN would panic pgx's background ticker.
	if poolCfg.HealthCheckPeriod <= 0 {
		return nil, errors.New("db: health check period must be positive")
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("db: connect: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db: ping: %w", err)
	}
	if cfg.WaitForMinConns && minimum > 1 {
		if err := warmPool(ctx, pool, minimum); err != nil {
			pool.Close()
			return nil, fmt.Errorf("db: warm pool: %w", err)
		}
	}
	return &DB{pool: pool, cfg: cfg}, nil
}

func warmPool(ctx context.Context, pool *pgxpool.Pool, minimum int32) error {
	// Hold distinct leases until the target is reached. Release them before
	// Connect closes the pool on any error, including a startup deadline.
	for range minimum {
		conn, err := pool.Acquire(ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
	}
	return nil
}

// WrapPool wraps an existing *pgxpool.Pool as a *DB.
func WrapPool(pool *pgxpool.Pool) *DB {
	return &DB{pool: pool}
}

// Pool returns the underlying *pgxpool.Pool.
func (d *DB) Pool() *pgxpool.Pool { return d.pool }

// Close releases all pooled database connections.
func (d *DB) Close() {
	if d.pool != nil {
		d.pool.Close()
	}
}

// Q returns the active pgx.Tx inside WithTx, otherwise the pool. Operations
// attempted with another pool's context return ErrTransactionMismatch.
func (d *DB) Q(ctx context.Context) Querier {
	if active, ok := ctx.Value(txCtxKey{}).(*poolTransaction); ok {
		if active.pool != d.pool {
			return rejectedTransaction{}
		}
		return active.tx
	}
	return d.pool
}

// TxFromContext returns the active transaction stored by WithTx, if any.
func TxFromContext(ctx context.Context) (pgx.Tx, bool) {
	active, ok := ctx.Value(txCtxKey{}).(*poolTransaction)
	if !ok {
		return nil, false
	}
	return active.tx, true
}

// WithTx executes fn inside a PostgreSQL transaction, propagating the tx in ctx.
// If ctx already carries a transaction, fn reuses it without starting a nested tx.
func (d *DB) WithTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if active, ok := ctx.Value(txCtxKey{}).(*poolTransaction); ok {
		if active.pool != d.pool {
			return ErrTransactionMismatch
		}
		return fn(ctx)
	}
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		return fn(context.WithValue(ctx, txCtxKey{}, &poolTransaction{pool: d.pool, tx: tx}))
	})
}

// Migrate applies all pending SQL migrations inside an advisory-locked transaction.
func (d *DB) Migrate(ctx context.Context, migrations []Migration) error {
	if len(migrations) == 0 {
		return nil
	}
	sorted := append([]Migration(nil), migrations...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Version < sorted[j].Version })

	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('forest.db.migrations'))"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			CREATE TABLE IF NOT EXISTS forest_migrations (
				version    integer PRIMARY KEY,
				name       text NOT NULL,
				applied_at timestamptz NOT NULL DEFAULT now()
			)
		`)
		if err != nil {
			return err
		}

		applied := make(map[int]bool)
		rows, err := tx.Query(ctx, "SELECT version FROM forest_migrations")
		if err != nil {
			return err
		}
		for rows.Next() {
			var v int
			if err := rows.Scan(&v); err != nil {
				rows.Close()
				return err
			}
			applied[v] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		for _, m := range sorted {
			if applied[m.Version] {
				continue
			}
			if _, err := tx.Exec(ctx, m.UpSQL); err != nil {
				return fmt.Errorf("db: migration %d (%s) failed: %w", m.Version, m.Name, err)
			}
			if _, err := tx.Exec(ctx, "INSERT INTO forest_migrations(version, name) VALUES($1, $2)", m.Version, m.Name); err != nil {
				return err
			}
		}
		return nil
	})
}

// Module creates a global Forest DBModule that connects on OnModuleInit,
// optionally runs migrations, and closes cleanly on OnModuleDestroy.
func Module(cfg Config) *forest.Module {
	var instance *DB
	return forest.NewModule("db").
		Global().
		Providers(forest.Factory(func(_ *forest.Container) (*DB, error) {
			if instance != nil {
				return instance, nil
			}
			var err error
			instance, err = Connect(context.Background(), cfg)
			return instance, err
		})).
		OnInit(func(ctx context.Context, c *forest.Container) error {
			if cfg.AutoMigrate && len(cfg.Migrations) > 0 {
				d, err := forest.Resolve[*DB](c)
				if err != nil {
					return err
				}
				return d.Migrate(ctx, cfg.Migrations)
			}
			return nil
		}).
		OnDestroy(func(_ context.Context, _ *forest.Container) error {
			if instance != nil {
				instance.Close()
			}
			return nil
		})
}
