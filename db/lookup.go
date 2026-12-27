package db

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// LookupConfig bounds the resources used by a single reusable [Lookup].
type LookupConfig struct {
	Workers   int           // concurrent pool borrowers, default min(4, pool maximum)
	BatchSize int           // requests per network flush, default 16, maximum 128
	QueueSize int           // waiting jobs, default Workers * BatchSize
	Timeout   time.Duration // pool acquisition and database time per group, default 5s
}

// ErrLookupClosed is returned when a lookup has stopped accepting requests.
var ErrLookupClosed = errors.New("db: lookup closed")

// ErrLookupBusy means TryGet could not enqueue the read. It was not sent to PostgreSQL.
var ErrLookupBusy = errors.New("db: lookup queue full")

// LookupKey is restricted to immutable or value-only parameters. A caller
// may stop waiting while a worker is still encoding its key.
type LookupKey interface {
	string | int | int16 | int32 | int64 | uint | uint16 | uint32 | uint64 | [16]byte
}

// Lookup pipelines independent executions of one parameterized read. It is
// safe for concurrent use. Close it before closing the database pool.
type Lookup[K LookupKey, T any] struct {
	db        *DB
	sql, name string
	read      pgx.RowToFunc[T]
	cfg       LookupConfig
	inbox     atomic.Pointer[lookupQueue[K, T]]
	spare     sync.Pool
	workerCtx context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}

type lookupQueue[K LookupKey, T any] struct {
	jobs chan *lookupJob[K, T]
}

type lookupJob[K LookupKey, T any] struct {
	ctx   context.Context
	key   K
	value T
	err   error
	done  chan struct{}
	wait  atomic.Pointer[lookupWait]
}

// Only cancel the shared pool wait when its last caller leaves. A negative
// count means acquisition has finished and the connection must be left alone.
type lookupWait struct {
	left   atomic.Int32
	cancel context.CancelFunc
}

func (j *lookupJob[K, T]) abandon() {
	if wait := j.wait.Swap(nil); wait != nil && wait.left.Add(-1) == 0 {
		wait.cancel()
	}
}

// NewLookup prepares a reusable single-key lookup. Use a fixed read-only
// statement returning exactly one row, such as SELECT label FROM trails WHERE
// id=$1. Each execution has its own PostgreSQL synchronization point. No
// results are cached and identical inputs still execute separately. Requires
// server-side prepared statements. Reuse a single Lookup per query shape.
//
// Outside WithTx the workers acquire pooled connections with a shared
// background context. Do not depend on caller-specific connection hooks,
// session settings or query tracers. Use WithTx and Q for scoped state.
// read must be safe for concurrent calls and copy any borrowed row data.
func NewLookup[K LookupKey, T any](database *DB, sql string, read pgx.RowToFunc[T], cfg LookupConfig) (*Lookup[K, T], error) {
	if database == nil || database.pool == nil || strings.TrimSpace(sql) == "" || read == nil {
		return nil, errors.New("db: lookup requires a pool, SQL and row reader")
	}
	if cfg.Workers < 0 || cfg.BatchSize < 0 || cfg.BatchSize > 128 || cfg.QueueSize < 0 || cfg.Timeout < 0 {
		return nil, errors.New("db: invalid lookup configuration")
	}
	maxConns := int(database.pool.Config().MaxConns)
	if cfg.Workers == 0 {
		cfg.Workers = min(4, maxConns)
	}
	if cfg.Workers > maxConns {
		return nil, errors.New("db: lookup workers exceed pool maximum")
	}
	if cfg.BatchSize == 0 {
		cfg.BatchSize = 16
	}
	if cfg.QueueSize == 0 {
		cfg.QueueSize = cfg.Workers * cfg.BatchSize
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 5 * time.Second
	}
	// A distinct namespace avoids collisions with pgx's automatic statement cache.
	sum := sha256.Sum256([]byte(sql))
	ctx, cancel := context.WithCancel(context.Background())
	l := &Lookup[K, T]{
		db: database, sql: sql, name: fmt.Sprintf("forest_lookup_%x", sum[:20]),
		read: read, cfg: cfg,
		workerCtx: ctx, cancel: cancel,
	}
	inbox := &lookupQueue[K, T]{jobs: make(chan *lookupJob[K, T], cfg.QueueSize)}
	l.inbox.Store(inbox)
	l.spare.New = func() any { return &lookupJob[K, T]{done: make(chan struct{}, 1)} }
	for range cfg.Workers {
		l.wg.Go(func() { l.work(inbox.jobs) })
	}
	return l, nil
}

// Get returns pgx.ErrNoRows or pgx.ErrTooManyRows for a cardinality mismatch.
// Calls in a WithTx context go through that transaction directly. Otherwise
// cancellation stops the caller's wait. A read already sent to PostgreSQL may
// still finish, bounded by the worker timeout.
func (l *Lookup[K, T]) Get(ctx context.Context, key K) (T, error) {
	return l.get(ctx, key, true)
}

// TryGet is like Get, but returns ErrLookupBusy immediately if the queue is
// full. Once accepted, it waits for the result. Calls in a transaction bypass
// the queue just as they do with Get.
func (l *Lookup[K, T]) TryGet(ctx context.Context, key K) (T, error) {
	return l.get(ctx, key, false)
}

// Recycle only before submission or after the worker has signalled done.
func (l *Lookup[K, T]) recycle(job *lookupJob[K, T]) {
	var key K
	var value T
	job.ctx, job.key, job.value, job.err = nil, key, value, nil
	job.wait.Store(nil)
	l.spare.Put(job)
}

func (l *Lookup[K, T]) get(ctx context.Context, key K, wait bool) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	inbox := l.inbox.Load()
	if inbox == nil {
		return zero, ErrLookupClosed
	}
	if _, ok := TxFromContext(ctx); ok {
		rows, err := l.db.Q(ctx).Query(ctx, l.sql, key)
		if err != nil {
			return zero, err
		}
		return l.collect(rows)
	}
	job := l.spare.Get().(*lookupJob[K, T])
	job.ctx, job.key = ctx, key
	canceled, stopped := ctx.Done(), l.workerCtx.Done()
	// When there's room, avoid contending on the same shutdown channel
	// for every submission. Cancellation is checked again by the worker.
	select {
	case inbox.jobs <- job:
	default:
		if !wait {
			l.recycle(job)
			if err := ctx.Err(); err != nil {
				return zero, err
			}
			if l.inbox.Load() == nil {
				return zero, ErrLookupClosed
			}
			return zero, ErrLookupBusy
		}
		select {
		case inbox.jobs <- job:
		case <-canceled:
			l.recycle(job)
			return zero, ctx.Err()
		case <-stopped:
			l.recycle(job)
			return zero, ErrLookupClosed
		}
	}
	select {
	case <-job.done:
		// Only reuse work that has been handed back. On cancellation a
		// worker can still hold the key, so let that job be collected.
		v, err := job.value, job.err
		l.recycle(job)
		if err != nil && l.workerCtx.Err() != nil {
			return zero, ErrLookupClosed
		}
		if err != nil {
			return zero, err
		}
		return v, nil
	case <-canceled:
		job.abandon()
		return zero, ctx.Err()
	case <-stopped:
		return zero, ErrLookupClosed
	}
}

// Close stops all workers and releases their connections. It does not close
// the database. It may be called repeatedly.
func (l *Lookup[K, T]) Close() {
	// No sends can reference the queue after existing callers and workers
	// return. Leave it open for sends that race with shutdown.
	l.inbox.Store(nil)
	l.cancel()
	l.wg.Wait()
}

func (l *Lookup[K, T]) work(inbox <-chan *lookupJob[K, T]) {
	jobs := make([]*lookupJob[K, T], 0, l.cfg.BatchSize)
	var enc pgx.ExtendedQueryBuilder
	for {
		select {
		case <-l.workerCtx.Done():
			return
		case first := <-inbox:
			jobs = append(jobs, first)
		}
		// Never add a batching delay to a single caller.
	drain:
		for len(jobs) < cap(jobs) {
			select {
			case next := <-inbox:
				jobs = append(jobs, next)
			default:
				break drain
			}
		}
		l.flush(jobs, &enc)
		clear(jobs)
		jobs = jobs[:0]
	}
}

func (l *Lookup[K, T]) flush(jobs []*lookupJob[K, T], enc *pgx.ExtendedQueryBuilder) {
	// An error building or transmitting the pipeline must wake every
	// remaining waiter. Completed jobs have already been removed.
	var err error
	defer func() {
		if recover() != nil {
			err = errors.New("db: lookup worker panicked")
		}
		for _, job := range jobs {
			if job != nil {
				job.err = err
				job.done <- struct{}{}
			}
		}
	}()
	ctx, cancel := context.WithTimeout(l.workerCtx, l.cfg.Timeout)
	defer cancel()
	wait := &lookupWait{cancel: cancel}
	wait.left.Store(int32(len(jobs)))
	for i, job := range jobs {
		job.wait.Store(wait)
		// Pair publication with a second cancellation check. A caller
		// may have left while queued, before its wait was visible.
		if e := job.ctx.Err(); e != nil {
			job.abandon()
			jobs[i] = nil
			job.err = e
			job.done <- struct{}{}
		}
	}
	if wait.left.Load() == 0 {
		err = context.Canceled
		return
	}
	lease, err := l.db.pool.Acquire(ctx)
	if err != nil {
		return
	}
	defer lease.Release()
	if wait.left.Swap(-1) == 0 {
		err = context.Canceled
		return
	}
	conn := lease.Conn()
	sd, err := conn.Prepare(ctx, l.name, l.sql)
	if err != nil {
		return
	}
	pipe := conn.PgConn().StartPipeline(ctx)
	var stale bool
	defer func() {
		_ = pipe.Close()
		if stale {
			// Refresh the per-connection plan after schema changes or
			// DEALLOCATE. Leave retry policy to the caller.
			_ = conn.Deallocate(ctx, l.name)
		}
	}()
	count := 0
	for i, job := range jobs {
		if job == nil {
			continue
		}
		job.err = job.ctx.Err()
		if job.err == nil {
			job.err = enc.Build(conn.TypeMap(), sd, []any{job.key})
		}
		if job.err != nil {
			jobs[i] = nil
			job.done <- struct{}{}
			continue
		}
		pipe.SendQueryStatement(sd, enc.ParamValues, enc.ParamFormats, enc.ResultFormats)
		pipe.SendPipelineSync()
		count++
	}
	if count == 0 {
		return
	}
	if err = pipe.Flush(); err != nil {
		return
	}
	for i, job := range jobs {
		if job == nil {
			continue
		}
		var result any
		result, job.err = pipe.GetResults()
		var pgErr *pgconn.PgError
		if job.err != nil && !errors.As(job.err, &pgErr) {
			err = job.err
			return
		}
		if job.err == nil {
			rr, ok := result.(*pgconn.ResultReader)
			if !ok {
				err = errors.New("db: expected lookup result")
				return
			}
			rows := pgx.RowsFromResultReader(conn.TypeMap(), rr)
			job.value, job.err = l.collect(&lookupRows{Rows: rows})
		}
		// Never deliver an answer until its own ReadyForQuery arrives. A
		// protocol or connection error invalidates all remaining responses.
		result, err = pipe.GetResults()
		if err != nil && errors.As(err, &pgErr) {
			// An ErrorResponse at Sync belongs exclusively to this
			// execution. pgx requeues its Sync until ReadyForQuery.
			job.err = err
			result, err = pipe.GetResults()
		}
		if err != nil {
			return
		}
		if _, ok := result.(*pgconn.PipelineSync); !ok {
			err = errors.New("db: expected lookup sync")
			return
		}
		if job.err != nil && errors.As(job.err, &pgErr) && (pgErr.Code == "26000" || pgErr.Code == "0A000") {
			stale = true
		}
		jobs[i] = nil
		job.done <- struct{}{}
	}
}

// pgx.Rows.Scan creates two per-column slices to reuse scan plans across
// rows. A lookup decodes just one row, so use pgx's single-row scanner.
// Delegate RowScanner to pgx so custom scanners keep the full Rows contract.
type lookupRows struct {
	pgx.Rows
	scanErr error
}

func (r *lookupRows) Scan(dest ...any) error {
	if err := r.Err(); err != nil {
		return err
	}
	if len(dest) == 1 {
		if _, ok := dest[0].(pgx.RowScanner); ok {
			return r.Rows.Scan(dest...)
		}
	}
	err := pgx.ScanRow(r.TypeMap(), r.FieldDescriptions(), r.RawValues(), dest...)
	if err != nil {
		// A failed scan closes Rows and remains visible via Err, even
		// when a custom decoder accidentally suppresses the error.
		r.scanErr = err
		r.Close()
	}
	return err
}

func (r *lookupRows) Err() error {
	if r.scanErr != nil {
		return r.scanErr
	}
	return r.Rows.Err()
}

// A panic in the caller's decoder must not discard other callers' results.
func (l *Lookup[K, T]) collect(rows pgx.Rows) (v T, err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("db: lookup row reader panicked")
		}
	}()
	return pgx.CollectExactlyOneRow(rows, l.read)
}
