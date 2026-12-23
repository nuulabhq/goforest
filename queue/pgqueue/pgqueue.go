// Package pgqueue is a PostgreSQL job queue implementing pkg/queue's Queue
// interface, with leases, heartbeats, retries with backoff, idempotency keys,
// a dead-letter table, delayed jobs and stats.
//
// Jobs live in one table; a claim is a SELECT … FOR UPDATE SKIP LOCKED that leases the job in
// the same statement (the atomic single-agent checkout); the holder renews
// its lease with heartbeats; a reaper requeues jobs whose lease expired, or
// dead-letters them when their attempts are spent; a failure is retried with
// backoff (1, 5, then 15 minutes with ±20 % jitter by default); an
// idempotency key makes minting the same job twice return the first one.
// Completion and failure are fenced by the lease id, so a worker that lost
// its lease cannot complete a job someone else now holds.
//
// Two ways to run jobs:
//
//   - Natively: Claim, then Lease.Heartbeat / Complete / Fail, or Process,
//     which does all of that (heartbeats, the reaper, panics) for a Handler.
//   - With pkg/queue's Worker: Dequeue claims with a lease; attach
//     q.StatusListener() with Worker.OnStatus so completed jobs are marked
//     succeeded and running jobs keep their lease. Retries and the DLQ go
//     through Enqueue and MoveToDLQ as for every queue.
//
// q implements queue.Queue, queue.DelayedEnqueuer, queue.ScheduledCounter
// and queue.DLQMover.
package pgqueue

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nuulabhq/goforest/queue"
	"github.com/nuulabhq/goforest/trace"
)

// Metadata keys.
const (
	// MetaIdempotencyKey on Job.Metadata is the job's idempotency key.
	MetaIdempotencyKey = "idempotency_key"
	// MetaLeaseID is set by Dequeue to the lease the job is held under.
	MetaLeaseID = "pgqueue.lease_id"
)

// Errors.
var (
	ErrLeaseLost = errors.New("pgqueue: lease lost") // the job is no longer held under this lease
	ErrClosed    = errors.New("pgqueue: closed")
)

// Config configures a Queue.
type Config struct {
	// Schema holds the tables (default "forest_queue").
	Schema string
	// Queue names this queue; several queues share the tables (default "default").
	Queue string
	// WorkerID is recorded as leased_by (default host-pid).
	WorkerID string
	// LeaseDuration is how long a claim or heartbeat holds a job (default 60 s).
	LeaseDuration time.Duration
	// ReapGrace is how long after expiry a lease is reaped (default 30 s).
	ReapGrace time.Duration
	// PollInterval is how often Dequeue and Process look for work (default 250 ms).
	PollInterval time.Duration
	// MaxAttempts applies to jobs with no MaxRetries (default 3 attempts).
	MaxAttempts int
	// Backoff is the wait before attempt n+1 after n failed attempts
	// (default DefaultBackoff).
	Backoff func(attempts int) time.Duration
	// SkipMigrate does not run migrations on New.
	SkipMigrate bool
}

func (c *Config) defaults() error {
	if c.Schema == "" {
		c.Schema = "forest_queue"
	}
	if !schemaRe.MatchString(c.Schema) {
		return fmt.Errorf("pgqueue: schema %q must match %s", c.Schema, schemaRe)
	}
	if c.Queue == "" {
		c.Queue = "default"
	}
	if c.WorkerID == "" {
		h, _ := os.Hostname()
		c.WorkerID = h + "-" + strconv.Itoa(os.Getpid())
	}
	if c.LeaseDuration <= 0 {
		c.LeaseDuration = 60 * time.Second
	}
	if c.ReapGrace < 0 {
		c.ReapGrace = 0
	} else if c.ReapGrace == 0 {
		c.ReapGrace = 30 * time.Second
	}
	if c.PollInterval <= 0 {
		c.PollInterval = 250 * time.Millisecond
	}
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = 3
	}
	if c.Backoff == nil {
		c.Backoff = DefaultBackoff
	}
	return nil
}

var schemaRe = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// Queue is a PostgreSQL job queue.
type Queue struct {
	pool  *pgxpool.Pool
	cfg   Config
	sql   sqlText
	owned bool

	closed atomic.Bool
	mu     sync.Mutex
	wake   chan struct{} // closed and replaced on local Enqueue
	beats  map[string]context.CancelFunc
}

var (
	_ queue.Queue            = (*Queue)(nil)
	_ queue.DelayedEnqueuer  = (*Queue)(nil)
	_ queue.ScheduledCounter = (*Queue)(nil)
	_ queue.ScheduledLister  = (*Queue)(nil)
	_ queue.DLQMover         = (*Queue)(nil)
)

// New returns a Queue on pool and runs the migrations (unless SkipMigrate).
func New(ctx context.Context, pool *pgxpool.Pool, cfg Config) (*Queue, error) {
	if pool == nil {
		return nil, errors.New("pgqueue: nil pool")
	}
	if err := cfg.defaults(); err != nil {
		return nil, err
	}
	q := &Queue{pool: pool, cfg: cfg, sql: buildSQL(cfg.Schema), wake: make(chan struct{}), beats: map[string]context.CancelFunc{}}
	if !cfg.SkipMigrate {
		if err := q.Migrate(ctx); err != nil {
			return nil, err
		}
	}
	return q, nil
}

// Open connects to databaseURL; Close closes the pool.
func Open(ctx context.Context, databaseURL string, cfg Config) (*Queue, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("pgqueue: %w", err)
	}
	q, err := New(ctx, pool, cfg)
	if err != nil {
		pool.Close()
		return nil, err
	}
	q.owned = true
	return q, nil
}

// Migrate creates the schema and tables, in one transaction under an
// advisory lock.
func (q *Queue) Migrate(ctx context.Context) error {
	return pgx.BeginFunc(ctx, q.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "forest-pgqueue:"+q.cfg.Schema); err != nil {
			return fmt.Errorf("pgqueue migrate lock: %w", err)
		}
		if _, err := tx.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS `+pgx.Identifier{q.cfg.Schema}.Sanitize()); err != nil {
			return fmt.Errorf("pgqueue migrate: %w", err)
		}
		mt := table(q.cfg.Schema, "schema_migrations")
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS `+mt+` (version int PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
			return fmt.Errorf("pgqueue migrate: %w", err)
		}
		var cur int
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM `+mt).Scan(&cur); err != nil {
			return err
		}
		for v := cur + 1; v <= len(migrations); v++ {
			if _, err := tx.Exec(ctx, render(q.cfg.Schema, migrations[v-1])); err != nil {
				return fmt.Errorf("pgqueue migration %d: %w", v, err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO `+mt+` (version) VALUES ($1)`, v); err != nil {
				return err
			}
		}
		return nil
	})
}

// Config returns the effective configuration.
func (q *Queue) Config() Config { return q.cfg }

// Pool returns the underlying pool.
func (q *Queue) Pool() *pgxpool.Pool { return q.pool }

// Close stops heartbeats started by StatusListener, wakes waiting Dequeue
// calls and closes the pool when the Queue opened it.
func (q *Queue) Close() error {
	if q.closed.Swap(true) {
		return nil
	}
	q.mu.Lock()
	for _, cancel := range q.beats {
		cancel()
	}
	q.beats = map[string]context.CancelFunc{}
	close(q.wake)
	q.mu.Unlock()
	if q.owned {
		q.pool.Close()
	}
	return nil
}

func (q *Queue) signal() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed.Load() {
		return
	}
	close(q.wake)
	q.wake = make(chan struct{})
}

func (q *Queue) waitChan() <-chan struct{} {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.wake
}

func newLeaseID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func newJobID() string { return newLeaseID() }

func secs(d time.Duration) float64 {
	if d < 0 {
		return 0
	}
	return d.Seconds()
}

/* ───────────────────────── enqueue ───────────────────────── */

// snapshotMetadata copies a job's metadata without the lease id. The caller
// owns the job while enqueueing it, as with every pkg/queue queue.
func snapshotMetadata(job *queue.Job) map[string]string {
	out := map[string]string{}
	for k, v := range job.Metadata {
		if k != "" && k != MetaLeaseID {
			out[k] = v
		}
	}
	return out
}

// Enqueue adds a job to run now. A job whose id already exists is re-queued
// (this is how queue.Worker retries: with Attempts raised, the job waits for
// Backoff(Attempts) first). A job whose idempotency key (Metadata
// "idempotency_key") is already used in this queue is not added: job.ID is
// set to the existing job's id and nil is returned.
func (q *Queue) Enqueue(ctx context.Context, job *queue.Job) error {
	delay := time.Duration(0)
	if job.Attempts > 0 {
		delay = q.cfg.Backoff(job.Attempts)
	}
	_, err := q.enqueue(ctx, job, delay)
	return err
}

// EnqueueAt makes job available at or after at (queue.DelayedEnqueuer).
func (q *Queue) EnqueueAt(ctx context.Context, job *queue.Job, at time.Time) error {
	if at.After(time.Now()) {
		job.RunAt = at
	}
	_, err := q.enqueue(ctx, job, time.Until(at))
	return err
}

// EnqueueDelayed is EnqueueAt(ctx, job, time.Now().Add(delay)).
func (q *Queue) EnqueueDelayed(ctx context.Context, job *queue.Job, delay time.Duration) error {
	return q.EnqueueAt(ctx, job, time.Now().Add(delay))
}

// EnqueueUnique enqueues job under idempotency key key and reports whether it
// was created (false: a job with that key exists; job.ID is set to its id).
func (q *Queue) EnqueueUnique(ctx context.Context, job *queue.Job, key string) (bool, error) {
	job.WithMetadata(MetaIdempotencyKey, key)
	return q.enqueue(ctx, job, 0)
}

func (q *Queue) enqueue(ctx context.Context, job *queue.Job, delay time.Duration) (created bool, err error) {
	if q.closed.Load() {
		return false, ErrClosed
	}
	if job == nil || job.Type == "" {
		return false, errors.New("pgqueue: job needs a type")
	}
	if job.ID == "" {
		job.ID = newJobID()
	}
	if job.CreatedAt.IsZero() {
		job.CreatedAt = time.Now()
	}
	if job.MaxRetries <= 0 {
		job.MaxRetries = q.cfg.MaxAttempts
	}
	var payload any
	if len(job.Payload) > 0 {
		if !json.Valid(job.Payload) {
			return false, errors.New("pgqueue: payload is not valid JSON")
		}
		payload = string(job.Payload)
	}
	meta := snapshotMetadata(job)
	if trace.FromContext(ctx) != nil {
		if _, _, ok := trace.Extract(meta); !ok {
			trace.Inject(ctx, meta)
			for k, v := range meta {
				job.WithMetadata(k, v)
			}
		}
	}
	metaJSON, _ := json.Marshal(meta)
	key := meta[MetaIdempotencyKey]

	err = q.pool.QueryRow(ctx, q.sql.enqueue, job.ID, q.cfg.Queue, job.Type, payload, string(metaJSON),
		job.Priority, job.Attempts, job.MaxRetries, secs(delay), key).Scan(&created)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" && key != "" {
		var existing string
		if e := q.pool.QueryRow(ctx, `SELECT id FROM `+q.sql.jobs+` WHERE queue = $1 AND idempotency_key = $2`,
			q.cfg.Queue, key).Scan(&existing); e != nil {
			return false, fmt.Errorf("pgqueue: idempotency lookup: %w", e)
		}
		job.ID = existing
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("pgqueue enqueue: %w", err)
	}
	if delay <= 0 {
		q.signal()
	}
	return created, nil
}

/* ───────────────────────── claim and leases ───────────────────────── */

// Lease is a claimed job. Its methods are fenced by the lease id.
type Lease struct {
	Job       *queue.Job
	ID        string
	ExpiresAt time.Time
	q         *Queue
}

func scanJob(row pgx.Row, extra ...any) (*queue.Job, error) {
	var (
		j        queue.Job
		payload  []byte
		metadata []byte
		maxAtt   int
		key      string
	)
	dest := append([]any{&j.ID, &j.Type, &payload, &metadata, &j.Priority, &j.Attempts, &maxAtt, &j.RunAt, &j.CreatedAt, &key}, extra...)
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	j.Payload = json.RawMessage(payload)
	j.MaxRetries = maxAtt
	j.Metadata = map[string]string{}
	_ = json.Unmarshal(metadata, &j.Metadata)
	if key != "" {
		j.Metadata[MetaIdempotencyKey] = key
	}
	return &j, nil
}

// ClaimOptions narrow a claim.
type ClaimOptions struct {
	Types []string // only these job types
}

// Claim leases the next due job (highest priority, then oldest run_at), or
// returns nil, nil when none is due. Job.Attempts is the number of earlier
// attempts (pkg/queue's convention); this claim counts as one more.
func (q *Queue) Claim(ctx context.Context, opts *ClaimOptions) (*Lease, error) {
	if q.closed.Load() {
		return nil, ErrClosed
	}
	leaseID := newLeaseID()
	args := []any{q.cfg.Queue, leaseID, q.cfg.WorkerID, secs(q.cfg.LeaseDuration)}
	sql := q.sql.claim
	if opts != nil && len(opts.Types) > 0 {
		sql = q.sql.claimTypes
		args = append(args, opts.Types)
	}
	var expires time.Time
	job, err := scanJob(q.pool.QueryRow(ctx, sql, args...), &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pgqueue claim: %w", err)
	}
	job.Attempts-- // earlier attempts, as queue.Job counts them
	return &Lease{Job: job, ID: leaseID, ExpiresAt: expires, q: q}, nil
}

// Heartbeat renews a lease for LeaseDuration. ErrLeaseLost means the job is
// no longer held: stop working on it and discard the result.
func (q *Queue) Heartbeat(ctx context.Context, jobID, leaseID string) (time.Time, error) {
	var exp time.Time
	err := q.pool.QueryRow(ctx, q.sql.heartbeat, jobID, leaseID, secs(q.cfg.LeaseDuration)).Scan(&exp)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, ErrLeaseLost
	}
	return exp, err
}

// Complete marks a leased job succeeded with an optional JSON result. A
// replay of the same completion (same lease) is a no-op.
func (q *Queue) Complete(ctx context.Context, jobID, leaseID string, result json.RawMessage) error {
	var res any
	if len(result) > 0 {
		if !json.Valid(result) {
			return errors.New("pgqueue: result is not valid JSON")
		}
		res = string(result)
	}
	tag, err := q.pool.Exec(ctx, q.sql.complete, jobID, leaseID, res)
	if err != nil {
		return fmt.Errorf("pgqueue complete: %w", err)
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	var replay bool
	if err := q.pool.QueryRow(ctx, q.sql.completeReplay, jobID, leaseID).Scan(&replay); err == nil && replay {
		return nil
	}
	return ErrLeaseLost
}

// Fail ends a leased attempt with cause. A retryable failure is re-queued
// after Backoff(attempts) while attempts remain; otherwise, or when not
// retryable, the job is dead and copied to the dead-letter table.
func (q *Queue) Fail(ctx context.Context, jobID, leaseID string, cause error, retryable bool) error {
	msg := "failed"
	if cause != nil {
		msg = cutError(cause.Error())
	}
	return pgx.BeginFunc(ctx, q.pool, func(tx pgx.Tx) error {
		var attempts, maxAttempts int
		var worker string
		err := tx.QueryRow(ctx, q.sql.lockLeased, jobID, leaseID).Scan(&attempts, &maxAttempts, &worker)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLeaseLost
		}
		if err != nil {
			return err
		}
		if retryable && attempts < maxAttempts {
			_, err := tx.Exec(ctx, q.sql.failRetry, jobID, msg, secs(q.cfg.Backoff(attempts)))
			return err
		}
		if !retryable {
			msg = "permanent: " + msg
		}
		if _, err := tx.Exec(ctx, q.sql.toDead, jobID, cutError(msg)); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, q.sql.insertDeadFromJob, []string{jobID}, worker)
		return err
	})
}

// Heartbeat renews the lease.
func (l *Lease) Heartbeat(ctx context.Context) error {
	exp, err := l.q.Heartbeat(ctx, l.Job.ID, l.ID)
	if err == nil {
		l.ExpiresAt = exp
	}
	return err
}

// Complete marks the job succeeded.
func (l *Lease) Complete(ctx context.Context, result json.RawMessage) error {
	return l.q.Complete(ctx, l.Job.ID, l.ID, result)
}

// Fail ends the attempt (see Queue.Fail).
func (l *Lease) Fail(ctx context.Context, cause error, retryable bool) error {
	return l.q.Fail(ctx, l.Job.ID, l.ID, cause, retryable)
}

// Reap requeues jobs whose lease expired more than ReapGrace ago, or
// dead-letters them when their attempts are spent. It returns how many it
// requeued and how many died. Run it every few seconds (Process does).
func (q *Queue) Reap(ctx context.Context) (requeued, dead int, err error) {
	err = pgx.BeginFunc(ctx, q.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, q.sql.reap, secs(q.cfg.ReapGrace), q.cfg.Queue, backoffTable(q.cfg.Backoff, 10))
		if err != nil {
			return err
		}
		var deadIDs []string
		for rows.Next() {
			var id, status string
			if err := rows.Scan(&id, &status); err != nil {
				rows.Close()
				return err
			}
			if status == StatusDead {
				deadIDs = append(deadIDs, id)
			} else {
				requeued++
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		dead = len(deadIDs)
		if dead > 0 {
			if _, err := tx.Exec(ctx, q.sql.insertDeadFromJob, deadIDs, "reaper"); err != nil {
				return err
			}
		}
		return nil
	})
	if requeued > 0 {
		q.signal()
	}
	return requeued, dead, err
}

/* ───────────────────────── queue.Queue ───────────────────────── */

// Dequeue claims the next due job, waiting up to timeout; nil, nil on
// timeout. The job is leased, not removed: it carries its lease id in
// Metadata[MetaLeaseID]. Complete it (Complete, or StatusListener with
// queue.Worker), or the reaper re-queues it when the lease expires.
func (q *Queue) Dequeue(ctx context.Context, timeout time.Duration) (*queue.Job, error) {
	deadline := time.Now().Add(timeout)
	for {
		wake := q.waitChan()
		l, err := q.Claim(ctx, nil)
		if err != nil || l != nil {
			if l != nil {
				l.Job.WithMetadata(MetaLeaseID, l.ID)
				return l.Job, nil
			}
			return nil, err
		}
		wait := time.Until(deadline)
		if wait <= 0 {
			return nil, nil
		}
		if wait > q.cfg.PollInterval {
			wait = q.cfg.PollInterval
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-wake:
			t.Stop()
			if q.closed.Load() {
				return nil, ErrClosed
			}
		case <-t.C:
		}
	}
}

// Peek returns the next due job without claiming it.
func (q *Queue) Peek(ctx context.Context) (*queue.Job, error) {
	j, err := scanJob(q.pool.QueryRow(ctx, q.sql.peek, q.cfg.Queue))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return j, err
}

// Len counts due queued jobs (not the delayed ones: see ScheduledLen).
func (q *Queue) Len(ctx context.Context) (int64, error) {
	var n int64
	err := q.pool.QueryRow(ctx, q.sql.lenDue, q.cfg.Queue).Scan(&n)
	return n, err
}

// ScheduledLen counts queued jobs whose run_at is still ahead.
func (q *Queue) ScheduledLen(ctx context.Context) (int64, error) {
	var n int64
	err := q.pool.QueryRow(ctx, q.sql.lenScheduled, q.cfg.Queue).Scan(&n)
	return n, err
}

// ListScheduled returns up to limit delayed jobs, soonest first
// (queue.ScheduledLister). limit <= 0 means 100.
func (q *Queue) ListScheduled(ctx context.Context, limit int) ([]*queue.Job, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := q.pool.Query(ctx, q.sql.listScheduled, q.cfg.Queue, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*queue.Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// MoveToDLQ dead-letters job with reason (queue.DLQMover): the jobs row
// becomes dead and the job is copied to the dead-letter table.
func (q *Queue) MoveToDLQ(ctx context.Context, job *queue.Job, reason string) error {
	q.stopBeat(job.ID)
	meta := snapshotMetadata(job)
	snapshot, _ := json.Marshal(struct {
		ID         string            `json:"id"`
		Type       string            `json:"type"`
		Payload    json.RawMessage   `json:"payload,omitempty"`
		Priority   int               `json:"priority,omitempty"`
		CreatedAt  time.Time         `json:"created_at"`
		Attempts   int               `json:"attempts"`
		MaxRetries int               `json:"max_retries"`
		Metadata   map[string]string `json:"metadata,omitempty"`
	}{job.ID, job.Type, job.Payload, job.Priority, job.CreatedAt, job.Attempts, job.MaxRetries, meta})
	return pgx.BeginFunc(ctx, q.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, q.sql.toDead, job.ID, cutError(reason)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, q.sql.insertDead, q.cfg.Queue, job.ID, job.Type, string(snapshot), cutError(reason), job.Attempts, q.cfg.WorkerID)
		return err
	})
}

/* ───────────────────────── dead letters ───────────────────────── */

// DeadJob is a row of the dead-letter table.
type DeadJob struct {
	ID       string          `json:"id"`
	Type     string          `json:"type"`
	Job      json.RawMessage `json:"job"`
	Reason   string          `json:"reason"`
	Attempts int             `json:"attempts"`
	Worker   string          `json:"worker,omitempty"`
	FailedAt time.Time       `json:"failed_at"`
}

// DeadJobs lists the newest dead-lettered jobs.
func (q *Queue) DeadJobs(ctx context.Context, limit int) ([]DeadJob, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := q.pool.Query(ctx, q.sql.deadList, q.cfg.Queue, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeadJob
	for rows.Next() {
		var d DeadJob
		var job []byte
		if err := rows.Scan(&d.ID, &d.Type, &job, &d.Reason, &d.Attempts, &d.Worker, &d.FailedAt); err != nil {
			return nil, err
		}
		d.Job = job
		out = append(out, d)
	}
	return out, rows.Err()
}

// RetryDead puts a dead job back in the queue with a fresh attempt budget
// and removes its dead-letter row. A job that only exists in
// the dead-letter table (moved there by MoveToDLQ for a foreign job) is
// enqueued again from its snapshot.
func (q *Queue) RetryDead(ctx context.Context, id string) error {
	var recreate *queue.Job
	err := pgx.BeginFunc(ctx, q.pool, func(tx pgx.Tx) error {
		var snap []byte
		if err := tx.QueryRow(ctx, q.sql.deadGet, q.cfg.Queue, id).Scan(&snap); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("pgqueue: no dead job %q", id)
			}
			return err
		}
		tag, err := tx.Exec(ctx, q.sql.requeueDead, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			var j queue.Job
			if err := json.Unmarshal(snap, &j); err != nil {
				return fmt.Errorf("pgqueue: dead job %q snapshot: %w", id, err)
			}
			j.Attempts = 0
			recreate = &j
		}
		_, err = tx.Exec(ctx, q.sql.deadDelete, q.cfg.Queue, id)
		return err
	})
	if err != nil {
		return err
	}
	if recreate != nil {
		return q.Enqueue(ctx, recreate)
	}
	q.signal()
	return nil
}

/* ───────────────────────── stats and housekeeping ───────────────────────── */

// Stats are a queue's counts.
type Stats struct {
	Queued          int64         `json:"queued"`    // due now
	Scheduled       int64         `json:"scheduled"` // run_at ahead
	Leased          int64         `json:"leased"`
	ExpiredLeases   int64         `json:"expired_leases"` // leased, past expiry, not yet reaped
	Succeeded       int64         `json:"succeeded"`
	Dead            int64         `json:"dead"`
	OldestQueuedAge time.Duration `json:"oldest_queued_age"`
}

// Stats counts the queue's jobs by state.
func (q *Queue) Stats(ctx context.Context) (Stats, error) {
	var s Stats
	var age float64
	err := q.pool.QueryRow(ctx, q.sql.stats, q.cfg.Queue).Scan(&s.Queued, &s.Scheduled, &s.Leased, &s.ExpiredLeases, &s.Succeeded, &s.Dead, &age)
	s.OldestQueuedAge = time.Duration(age * float64(time.Second))
	return s, err
}

// JobInfo is one job's row.
type JobInfo struct {
	Job            *queue.Job
	Status         string
	LastError      string
	LeasedBy       string
	LeaseExpiresAt *time.Time
}

// Get reads one job by id.
func (q *Queue) Get(ctx context.Context, id string) (*JobInfo, error) {
	var info JobInfo
	job, err := scanJob(q.pool.QueryRow(ctx, q.sql.jobGet, id), &info.Status, &info.LastError, &info.LeasedBy, &info.LeaseExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("pgqueue: no job %q", id)
	}
	if err != nil {
		return nil, err
	}
	info.Job = job
	return &info, nil
}

// PurgeSucceeded deletes succeeded jobs finished more than olderThan ago
// (their idempotency keys are then free again).
func (q *Queue) PurgeSucceeded(ctx context.Context, olderThan time.Duration) (int64, error) {
	tag, err := q.pool.Exec(ctx, q.sql.purge, q.cfg.Queue, secs(olderThan))
	return tag.RowsAffected(), err
}

// Recent returns the latest jobs in this queue across all workers. A job ID
// selects a single row. Status uses the public queue.JobStatus vocabulary.
func (q *Queue) Recent(ctx context.Context, id, status string, limit int) ([]JobInfo, error) {
	if limit <= 0 || limit > 10000 {
		limit = 10000
	}
	if status == "all" {
		status = ""
	}
	rows, err := q.pool.Query(ctx, `SELECT `+jobColumns+`, public_status, coalesce(last_error,''),coalesce(leased_by,''),lease_expires_at
 FROM (SELECT *,CASE status
 WHEN 'queued' THEN CASE WHEN run_at>now() THEN 'scheduled' ELSE 'pending' END
 WHEN 'leased' THEN 'running' WHEN 'dead' THEN 'failed' WHEN 'succeeded' THEN 'completed' END AS public_status
 FROM `+q.sql.jobs+` WHERE queue=$1 AND ($2='' OR id=$2)) j
 WHERE ($3='' OR public_status=$3) ORDER BY created_at DESC,seq DESC LIMIT $4`, q.cfg.Queue, id, status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []JobInfo
	for rows.Next() {
		var item JobInfo
		job, err := scanJob(rows, &item.Status, &item.LastError, &item.LeasedBy, &item.LeaseExpiresAt)
		if err != nil {
			return nil, err
		}
		item.Job = job
		list = append(list, item)
	}
	return list, rows.Err()
}

// PurgeDead deletes only the dead letters and corresponding terminal jobs in this queue.
func (q *Queue) PurgeDead(ctx context.Context) error {
	_, err := q.pool.Exec(ctx, `WITH gone AS (DELETE FROM `+q.sql.dead+` WHERE queue=$1 RETURNING id)
 DELETE FROM `+q.sql.jobs+` WHERE queue=$1 AND status='dead' AND id IN (SELECT id FROM gone)`, q.cfg.Queue)
	return err
}
