package orm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/db"
	"github.com/nuulabhq/goforest/trace"
)

// ErrNotFound is returned when a single-record query finds no matching row.
var ErrNotFound = errors.New("orm: record not found")

// ExecResult abstracts the outcome of an INSERT/UPDATE/DELETE statement.
type ExecResult struct {
	RowsAffected int64
	LastInsertID int64
}

// Row abstracts scanning a single result row.
type Row interface {
	Scan(dest ...any) error
}

// Rows abstracts iterating over query result rows.
type Rows interface {
	Next() bool
	Columns() ([]string, error)
	Scan(dest ...any) error
	Err() error
	Close() error
}

// Executor is the low-level database driver contract used by Forest ORM.
// Adapters are provided for *db.DB / *pgxpool.Pool and *sql.DB, and custom
// executors can be supplied for testing or alternate drivers.
type Executor interface {
	Exec(ctx context.Context, query string, args ...any) (ExecResult, error)
	Query(ctx context.Context, query string, args ...any) (Rows, error)
	QueryRow(ctx context.Context, query string, args ...any) Row
	Begin(ctx context.Context) (TxExecutor, error)
	Close() error
}

// TxExecutor is a transactional Executor.
type TxExecutor interface {
	Executor
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}

type ormTxKey struct{}
type ormTxDepthKey struct{}

type transaction struct {
	owner *Engine
	tx    TxExecutor
}

// ErrTransactionMismatch indicates use of another engine's transaction
// or replacement of the active transaction by query middleware.
var ErrTransactionMismatch = errors.New("orm: transaction context mismatch")

func transactionFrom(ctx context.Context) *transaction {
	tx, _ := ctx.Value(ormTxKey{}).(*transaction)
	return tx
}

// Bind raw db.WithTx contexts to the matching PGX engine before middleware
// runs. The same identity then protects reads, writes and nested savepoints.
func (e *Engine) transactionContext(ctx context.Context) (context.Context, *transaction, error) {
	if tx := transactionFrom(ctx); tx != nil {
		if tx.owner != e {
			return ctx, nil, fmt.Errorf("%w: transaction belongs to another engine", ErrTransactionMismatch)
		}
		return ctx, tx, nil
	}
	if _, active := db.TxFromContext(ctx); !active {
		return ctx, nil, nil
	}
	pg, ok := e.exec.(*pgxDBExecutor)
	if !ok {
		return ctx, nil, fmt.Errorf("%w: active db.WithTx requires its own PGX pool", ErrTransactionMismatch)
	}
	tx, ok := pg.db.Q(ctx).(pgx.Tx)
	if !ok {
		return ctx, nil, fmt.Errorf("%w: %w", ErrTransactionMismatch, db.ErrTransactionMismatch)
	}
	bound := &transaction{owner: e, tx: &pgxTxAdapter{tx: tx}}
	return context.WithValue(ctx, ormTxKey{}, bound), bound, nil
}

func inTransaction(ctx context.Context) bool {
	if transactionFrom(ctx) != nil {
		return true
	}
	_, active := db.TxFromContext(ctx)
	return active
}

// QueryEvent carries metadata about an ORM operation passed to QueryMiddleware
// (Prisma $use / $extends style).
type QueryEvent struct {
	Table     string
	Operation string
	SQL       string
	Args      []any
}

// QueryMiddleware intercepts every ORM database operation (great for multi-tenant
// auditing, query metrics, circuit breaking, or custom logging).
type QueryMiddleware func(ctx context.Context, evt QueryEvent, next func(context.Context) error) error

// Engine is the root Forest ORM handle tying together an Executor, read replicas,
// Dialect, query cache, logger, slow-query threshold, query middleware, and validation settings.
type Engine struct {
	exec               Executor
	replicas           []Executor
	replicaSeq         atomic.Uint64
	migrationGate      chan struct{}
	cacheStore         cache.Store
	dialect            Dialect
	logger             *slog.Logger
	slowQueryThreshold time.Duration
	validateOnWrite    bool
	logQueries         bool
	middleware         []QueryMiddleware
}

// EngineOption configures an *Engine.
type EngineOption func(*Engine)

// WithLogger sets the structured logger for query and slow-query logs.
func WithLogger(l *slog.Logger) EngineOption {
	return func(e *Engine) {
		if l != nil {
			e.logger = l
		}
	}
}

// WithQueryLogging logs every SQL query and duration at debug level.
func WithQueryLogging(enabled bool) EngineOption {
	return func(e *Engine) { e.logQueries = enabled }
}

// WithSlowQueryThreshold logs a warning whenever a query exceeds d.
func WithSlowQueryThreshold(d time.Duration) EngineOption {
	return func(e *Engine) { e.slowQueryThreshold = d }
}

// WithValidateOnWrite runs forest.Validate before Create and Update (default true).
func WithValidateOnWrite(enabled bool) EngineOption {
	return func(e *Engine) { e.validateOnWrite = enabled }
}

// New creates an ORM Engine from any Executor and Dialect.
func New(exec Executor, dialect Dialect, opts ...EngineOption) *Engine {
	if dialect == nil {
		dialect = PostgresDialect{}
	}
	e := &Engine{
		exec:               exec,
		migrationGate:      make(chan struct{}, 1),
		dialect:            dialect,
		logger:             slog.Default(),
		slowQueryThreshold: 200 * time.Millisecond,
		validateOnWrite:    true,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(e)
		}
	}
	return e
}

// NewPGX creates a PostgreSQL ORM Engine backed by *db.DB (respecting db.WithTx).
func NewPGX(database *db.DB, opts ...EngineOption) *Engine {
	return New(&pgxDBExecutor{db: database}, PostgresDialect{}, opts...)
}

// NewPGXPool creates a PostgreSQL ORM Engine directly from a *pgxpool.Pool.
func NewPGXPool(pool *pgxpool.Pool, opts ...EngineOption) *Engine {
	return NewPGX(db.WrapPool(pool), opts...)
}

// NewSQL creates an ORM Engine backed by any standard *sql.DB and Dialect.
func NewSQL(sqlDB *sql.DB, dialect Dialect, opts ...EngineOption) *Engine {
	return New(&sqlDBExecutor{db: sqlDB}, dialect, opts...)
}

// Dialect returns the active SQL dialect.
func (e *Engine) Dialect() Dialect { return e.dialect }

// Use registers one or more QueryMiddleware interceptors on the ORM Engine
// (Prisma $use / $extends style).
func (e *Engine) Use(mw ...QueryMiddleware) *Engine {
	e.middleware = append(e.middleware, mw...)
	return e
}

func (e *Engine) runMiddleware(ctx context.Context, evt QueryEvent, leaf func(context.Context) error) error {
	if len(e.middleware) == 0 {
		return leaf(ctx)
	}
	fn := leaf
	for i := len(e.middleware) - 1; i >= 0; i-- {
		m := e.middleware[i]
		next := fn
		fn = func(c context.Context) error {
			return m(c, evt, next)
		}
	}
	return fn(ctx)
}

// Close closes the underlying database executor.
func (e *Engine) Close() error {
	if e.exec == nil {
		return nil
	}
	return e.exec.Close()
}

// Transaction executes fn inside a database transaction. The transaction is
// propagated through ctx so every Repository and QueryBuilder automatically
// participates. Nested Transaction calls use SQL SAVEPOINTs so an inner
// rollback does not abort the outer transaction. Passing the transaction's
// context to another engine returns ErrTransactionMismatch.
func (e *Engine) Transaction(ctx context.Context, fn func(ctx context.Context) error) error {
	ctx, outer, err := e.transactionContext(ctx)
	if err != nil {
		return err
	}
	if outer != nil {
		outerTx := outer.tx
		depth, _ := ctx.Value(ormTxDepthKey{}).(int)
		depth++
		spName := fmt.Sprintf("forest_sp_%d", depth)
		if _, err := outerTx.Exec(ctx, "SAVEPOINT "+spName); err != nil {
			return fmt.Errorf("orm: savepoint %s: %w", spName, err)
		}
		nestedCtx := context.WithValue(ctx, ormTxDepthKey{}, depth)
		defer func() {
			if r := recover(); r != nil {
				_, _ = outerTx.Exec(ctx, "ROLLBACK TO SAVEPOINT "+spName)
				panic(r)
			}
		}()
		if err := fn(nestedCtx); err != nil {
			_, _ = outerTx.Exec(ctx, "ROLLBACK TO SAVEPOINT "+spName)
			return err
		}
		if _, err := outerTx.Exec(ctx, "RELEASE SAVEPOINT "+spName); err != nil {
			return fmt.Errorf("orm: release savepoint %s: %w", spName, err)
		}
		return nil
	}

	// Make raw PGX operations on this pool part of the ORM transaction too.
	if pg, ok := e.exec.(*pgxDBExecutor); ok {
		return pg.db.WithTx(ctx, func(c context.Context) error {
			tx, _ := db.TxFromContext(c)
			return fn(context.WithValue(c, ormTxKey{}, &transaction{owner: e, tx: &pgxTxAdapter{tx: tx}}))
		})
	}

	tx, err := e.exec.Begin(ctx)
	if err != nil {
		return fmt.Errorf("orm: begin transaction: %w", err)
	}
	txCtx := context.WithValue(ctx, ormTxKey{}, &transaction{owner: e, tx: tx})
	defer func() {
		if r := recover(); r != nil {
			_ = tx.Rollback(ctx)
			panic(r)
		}
	}()
	if err := fn(txCtx); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("orm: commit transaction: %w", err)
	}
	return nil
}

// runSQL keeps routing, middleware, and observation consistent for writes,
// result sets and single-row scans.
func (e *Engine) runSQL(ctx context.Context, evt QueryEvent, allowReplica bool, run func(context.Context, Executor) error) error {
	ctx, outer, err := e.transactionContext(ctx)
	if err != nil {
		return err
	}
	ctx, sp := trace.Start(ctx, trace.KindInternal, fmt.Sprintf("orm.%s %s", evt.Operation, evt.Table),
		trace.WithAttrs(map[string]any{
			"db.system":    e.dialect.Name(),
			"db.table":     evt.Table,
			"db.operation": evt.Operation,
			"db.statement": evt.SQL,
		}),
	)
	start := time.Now()
	err = e.runMiddleware(ctx, evt, func(c context.Context) error {
		tx := transactionFrom(c)
		if outer != nil && tx != outer {
			return fmt.Errorf("%w: middleware replaced transaction context", ErrTransactionMismatch)
		}
		if tx != nil {
			if tx.owner != e {
				return ErrTransactionMismatch
			}
			return run(c, tx.tx)
		}
		if allowReplica && len(e.replicas) != 0 && !inTransaction(c) {
			idx := (e.replicaSeq.Add(1) - 1) % uint64(len(e.replicas))
			return run(c, e.replicas[idx])
		}
		return run(c, e.exec)
	})
	e.observeQuery(evt.Table, evt.Operation, evt.SQL, time.Since(start), err)
	sp.End(err)
	return err
}

func (e *Engine) execSQL(ctx context.Context, table, op, query string, args ...any) (ExecResult, error) {
	var res ExecResult
	err := e.runSQL(ctx, QueryEvent{Table: table, Operation: op, SQL: query, Args: args}, false, func(c context.Context, target Executor) error {
		var err error
		res, err = target.Exec(c, query, args...)
		return err
	})
	return res, err
}

func (e *Engine) querySQL(ctx context.Context, table, op, query string, args ...any) (Rows, error) {
	return e.queryRows(ctx, op != "migrate_status", table, op, query, args...)
}

func (e *Engine) queryRows(ctx context.Context, allowReplica bool, table, op, query string, args ...any) (Rows, error) {
	var rows Rows
	err := e.runSQL(ctx, QueryEvent{Table: table, Operation: op, SQL: query, Args: args}, allowReplica, func(c context.Context, target Executor) error {
		var err error
		rows, err = target.Query(c, query, args...)
		return err
	})
	if err != nil && rows != nil {
		// Middleware can reject a successful query after the driver returns.
		_ = rows.Close()
		return nil, err
	}
	return rows, err
}

type rowScanner func(...any) error

func (scan rowScanner) Scan(dest ...any) error { return scan(dest...) }

func (e *Engine) queryRowSQL(ctx context.Context, table, op, query string, args ...any) Row {
	// QueryRow defers driver errors to Scan. Run both inside the same
	// middleware call, including any deadline it installs.
	return rowScanner(func(dest ...any) error {
		allowReplica := op == "count" || op == "ping" || op == "select"
		return e.runSQL(ctx, QueryEvent{Table: table, Operation: op, SQL: query, Args: args}, allowReplica, func(c context.Context, target Executor) error {
			return target.QueryRow(c, query, args...).Scan(dest...)
		})
	})
}

func (e *Engine) observeQuery(table, op, query string, dur time.Duration, err error) {
	if e.logger == nil {
		return
	}
	if err != nil {
		e.logger.Error("orm query failed", "table", table, "op", op, "duration_ms", float64(dur.Microseconds())/1000.0, "sql", query, "error", err)
		return
	}
	if e.slowQueryThreshold > 0 && dur >= e.slowQueryThreshold {
		e.logger.Warn("orm slow query", "table", table, "op", op, "duration_ms", float64(dur.Microseconds())/1000.0, "sql", query)
		return
	}
	if e.logQueries {
		e.logger.Debug("orm query", "table", table, "op", op, "duration_ms", float64(dur.Microseconds())/1000.0, "sql", query)
	}
}

// Exec executes an arbitrary raw SQL write statement through the active executor/tx.
func (e *Engine) Exec(ctx context.Context, query string, args ...any) (ExecResult, error) {
	return e.execSQL(ctx, "raw", "exec", query, args...)
}

/* ───────────────────────── pgx / db.DB Adapter ───────────────────────── */

type pgxDBExecutor struct {
	db *db.DB
}

func (p *pgxDBExecutor) Exec(ctx context.Context, query string, args ...any) (ExecResult, error) {
	tag, err := p.db.Q(ctx).Exec(ctx, query, args...)
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{RowsAffected: tag.RowsAffected()}, nil
}

func (p *pgxDBExecutor) Query(ctx context.Context, query string, args ...any) (Rows, error) {
	rows, err := p.db.Q(ctx).Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return &pgxRowsAdapter{rows: rows}, nil
}

func (p *pgxDBExecutor) QueryRow(ctx context.Context, query string, args ...any) Row {
	return &pgxRowAdapter{row: p.db.Q(ctx).QueryRow(ctx, query, args...)}
}

func (p *pgxDBExecutor) Begin(ctx context.Context) (TxExecutor, error) {
	tx, err := p.db.Pool().Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &pgxTxAdapter{tx: tx}, nil
}

func (p *pgxDBExecutor) Close() error {
	p.db.Close()
	return nil
}

type pgxTxAdapter struct {
	tx pgx.Tx
}

func (p *pgxTxAdapter) Exec(ctx context.Context, query string, args ...any) (ExecResult, error) {
	tag, err := p.tx.Exec(ctx, query, args...)
	if err != nil {
		return ExecResult{}, err
	}
	return ExecResult{RowsAffected: tag.RowsAffected()}, nil
}

func (p *pgxTxAdapter) Query(ctx context.Context, query string, args ...any) (Rows, error) {
	rows, err := p.tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return &pgxRowsAdapter{rows: rows}, nil
}

func (p *pgxTxAdapter) QueryRow(ctx context.Context, query string, args ...any) Row {
	return &pgxRowAdapter{row: p.tx.QueryRow(ctx, query, args...)}
}

func (p *pgxTxAdapter) Begin(ctx context.Context) (TxExecutor, error) {
	sub, err := p.tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &pgxTxAdapter{tx: sub}, nil
}

func (p *pgxTxAdapter) Commit(ctx context.Context) error   { return p.tx.Commit(ctx) }
func (p *pgxTxAdapter) Rollback(ctx context.Context) error { return p.tx.Rollback(ctx) }
func (p *pgxTxAdapter) Close() error                       { return nil }

type pgxRowAdapter struct{ row pgx.Row }

func (r *pgxRowAdapter) Scan(dest ...any) error {
	err := r.row.Scan(dest...)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

type pgxRowsAdapter struct{ rows pgx.Rows }

func (r *pgxRowsAdapter) Next() bool { return r.rows.Next() }
func (r *pgxRowsAdapter) Columns() ([]string, error) {
	fds := r.rows.FieldDescriptions()
	cols := make([]string, len(fds))
	for i, fd := range fds {
		cols[i] = string(fd.Name)
	}
	return cols, nil
}
func (r *pgxRowsAdapter) Scan(dest ...any) error { return r.rows.Scan(dest...) }
func (r *pgxRowsAdapter) Err() error             { return r.rows.Err() }
func (r *pgxRowsAdapter) Close() error           { r.rows.Close(); return nil }

/* ───────────────────────── database/sql Adapter ───────────────────────── */

// Both *sql.DB and *sql.Conn implement this contract. Session locks must
// stay on the same connection for the full migration, including transactions.
type sqlDatabase interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
	Close() error
}
type sqlDBExecutor struct {
	db sqlDatabase
}

func (s *sqlDBExecutor) Exec(ctx context.Context, query string, args ...any) (ExecResult, error) {
	res, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return ExecResult{}, err
	}
	aff, _ := res.RowsAffected()
	id, _ := res.LastInsertId()
	return ExecResult{RowsAffected: aff, LastInsertID: id}, nil
}

func (s *sqlDBExecutor) Query(ctx context.Context, query string, args ...any) (Rows, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return &sqlRowsAdapter{rows: rows}, nil
}

func (s *sqlDBExecutor) QueryRow(ctx context.Context, query string, args ...any) Row {
	return &sqlRowAdapter{row: s.db.QueryRowContext(ctx, query, args...)}
}

func (s *sqlDBExecutor) Begin(ctx context.Context) (TxExecutor, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	return &sqlTxAdapter{tx: tx}, nil
}

func (s *sqlDBExecutor) Close() error { return s.db.Close() }

type sqlTxAdapter struct{ tx *sql.Tx }

func (s *sqlTxAdapter) Exec(ctx context.Context, query string, args ...any) (ExecResult, error) {
	res, err := s.tx.ExecContext(ctx, query, args...)
	if err != nil {
		return ExecResult{}, err
	}
	aff, _ := res.RowsAffected()
	id, _ := res.LastInsertId()
	return ExecResult{RowsAffected: aff, LastInsertID: id}, nil
}

func (s *sqlTxAdapter) Query(ctx context.Context, query string, args ...any) (Rows, error) {
	rows, err := s.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return &sqlRowsAdapter{rows: rows}, nil
}

func (s *sqlTxAdapter) QueryRow(ctx context.Context, query string, args ...any) Row {
	return &sqlRowAdapter{row: s.tx.QueryRowContext(ctx, query, args...)}
}

func (s *sqlTxAdapter) Begin(_ context.Context) (TxExecutor, error) { return s, nil }
func (s *sqlTxAdapter) Commit(_ context.Context) error              { return s.tx.Commit() }
func (s *sqlTxAdapter) Rollback(_ context.Context) error            { return s.tx.Rollback() }
func (s *sqlTxAdapter) Close() error                                { return nil }

type sqlRowAdapter struct{ row *sql.Row }

func (r *sqlRowAdapter) Scan(dest ...any) error {
	err := r.row.Scan(dest...)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

type sqlRowsAdapter struct{ rows *sql.Rows }

func (r *sqlRowsAdapter) Next() bool                 { return r.rows.Next() }
func (r *sqlRowsAdapter) Columns() ([]string, error) { return r.rows.Columns() }
func (r *sqlRowsAdapter) Scan(dest ...any) error     { return r.rows.Scan(dest...) }
func (r *sqlRowsAdapter) Err() error                 { return r.rows.Err() }
func (r *sqlRowsAdapter) Close() error               { return r.rows.Close() }
