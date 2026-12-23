package pgqueue

import (
	"math/rand/v2"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Job states in the jobs table.
const (
	StatusQueued    = "queued"
	StatusLeased    = "leased"
	StatusSucceeded = "succeeded"
	StatusDead      = "dead"
)

// migrations are applied in order; never edit a released one, append.
var migrations = []string{
	`CREATE TABLE IF NOT EXISTS {{jobs}} (
	   id               text PRIMARY KEY,
	   queue            text NOT NULL,
	   type             text NOT NULL,
	   payload          jsonb,
	   metadata         jsonb NOT NULL DEFAULT '{}',
	   priority         integer NOT NULL DEFAULT 0,
	   status           text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'leased', 'succeeded', 'dead')),
	   attempts         integer NOT NULL DEFAULT 0,
	   max_attempts     integer NOT NULL DEFAULT 3,
	   run_at           timestamptz NOT NULL DEFAULT now(),
	   idempotency_key  text,
	   lease_id         text,
	   last_lease_id    text,
	   leased_by        text,
	   leased_at        timestamptz,
	   heartbeat_at     timestamptz,
	   lease_expires_at timestamptz,
	   last_error       text CHECK (char_length(last_error) <= 4096),
	   result           jsonb,
	   created_at       timestamptz NOT NULL DEFAULT now(),
	   updated_at       timestamptz NOT NULL DEFAULT now(),
	   finished_at      timestamptz,
	   seq              bigserial,
	   CHECK ((status = 'leased') = (lease_id IS NOT NULL))
	 );
	 CREATE UNIQUE INDEX IF NOT EXISTS jobs_idempotency ON {{jobs}} (queue, idempotency_key) WHERE idempotency_key IS NOT NULL;
	 CREATE INDEX IF NOT EXISTS jobs_claim ON {{jobs}} (queue, priority DESC, run_at, seq) WHERE status = 'queued';
	 CREATE INDEX IF NOT EXISTS jobs_reap ON {{jobs}} (lease_expires_at) WHERE status = 'leased';
	 CREATE TABLE IF NOT EXISTS {{dead_jobs}} (
	   queue     text NOT NULL,
	   id        text NOT NULL,
	   type      text NOT NULL,
	   job       jsonb NOT NULL,
	   reason    text NOT NULL,
	   attempts  integer NOT NULL,
	   worker    text,
	   failed_at timestamptz NOT NULL DEFAULT now(),
	   PRIMARY KEY (queue, id)
	 );`,
}

var placeholder = regexp.MustCompile(`\{\{([a-z_]+)\}\}`)

// sqlText holds every statement, rendered for one schema.
type sqlText struct {
	jobs, dead                           string
	enqueue, claim, claimTypes           string
	heartbeat, complete, completeReplay  string
	lockLeased, failRetry, toDead, reap  string
	insertDead, insertDeadFromJob        string
	peek, lenDue, lenScheduled, stats    string
	listScheduled                        string
	purge, deadList, deadGet, deadDelete string
	requeueDead, jobGet                  string
}

func table(schema, name string) string { return pgx.Identifier{schema, name}.Sanitize() }

func render(schema, sql string) string {
	return placeholder.ReplaceAllStringFunc(sql, func(m string) string {
		return table(schema, strings.Trim(m, "{}"))
	})
}

const jobColumns = `id, type, payload, metadata, priority, attempts, max_attempts, run_at, created_at, coalesce(idempotency_key, '')`

func buildSQL(schema string) sqlText {
	r := func(s string) string { return render(schema, s) }
	return sqlText{
		jobs: table(schema, "jobs"),
		dead: table(schema, "dead_jobs"),

		// $1 id, $2 queue, $3 type, $4 payload, $5 metadata, $6 priority,
		// $7 attempts, $8 max_attempts, $9 delay seconds, $10 idempotency key.
		// A row with the same id is re-queued (a retry from queue.Worker).
		enqueue: r(`INSERT INTO {{jobs}} AS j (id, queue, type, payload, metadata, priority, attempts, max_attempts, run_at, idempotency_key)
		  VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now() + make_interval(secs => $9), nullif($10, ''))
		  ON CONFLICT (id) DO UPDATE SET status = 'queued', type = EXCLUDED.type, payload = EXCLUDED.payload,
		    metadata = EXCLUDED.metadata, priority = EXCLUDED.priority, attempts = EXCLUDED.attempts,
		    max_attempts = EXCLUDED.max_attempts, run_at = EXCLUDED.run_at,
		    lease_id = NULL, leased_by = NULL, lease_expires_at = NULL, finished_at = NULL, updated_at = now()
		  RETURNING (xmax = 0)`),

		// $1 queue, $2 lease id, $3 worker, $4 lease seconds [, $5 types].
		claim:      r(claimSQL(false)),
		claimTypes: r(claimSQL(true)),

		// $1 id, $2 lease id, $3 lease seconds.
		heartbeat: r(`UPDATE {{jobs}} SET heartbeat_at = now(), lease_expires_at = now() + make_interval(secs => $3), updated_at = now()
		  WHERE id = $1 AND lease_id = $2 AND status = 'leased' RETURNING lease_expires_at`),

		// $1 id, $2 lease id, $3 result.
		complete: r(`UPDATE {{jobs}} SET status = 'succeeded', result = $3, finished_at = now(), last_error = NULL,
		    lease_id = NULL, leased_by = NULL, lease_expires_at = NULL, updated_at = now()
		  WHERE id = $1 AND lease_id = $2 AND status = 'leased'`),
		completeReplay: r(`SELECT status = 'succeeded' AND last_lease_id = $2 FROM {{jobs}} WHERE id = $1`),

		// $1 id, $2 lease id.
		lockLeased: r(`SELECT attempts, max_attempts, coalesce(leased_by, '') FROM {{jobs}}
		  WHERE id = $1 AND lease_id = $2 AND status = 'leased' FOR UPDATE`),
		// $1 id, $2 error, $3 delay seconds.
		failRetry: r(`UPDATE {{jobs}} SET status = 'queued', last_error = $2, run_at = now() + make_interval(secs => $3),
		    lease_id = NULL, leased_by = NULL, lease_expires_at = NULL, updated_at = now() WHERE id = $1`),
		// $1 id, $2 error.
		toDead: r(`UPDATE {{jobs}} SET status = 'dead', last_error = $2, finished_at = now(),
		    lease_id = NULL, leased_by = NULL, lease_expires_at = NULL, updated_at = now() WHERE id = $1`),

		// $1 grace seconds, $2 queue, $3 backoff seconds per attempt (float8[]).
		reap: r(`WITH expired AS (
		    SELECT id FROM {{jobs}} WHERE status = 'leased' AND queue = $2
		      AND lease_expires_at < now() - make_interval(secs => $1)
		    FOR UPDATE SKIP LOCKED)
		  UPDATE {{jobs}} AS j SET
		    status = CASE WHEN j.attempts >= j.max_attempts THEN 'dead' ELSE 'queued' END,
		    last_error = 'lease expired on ' || coalesce(j.leased_by, 'unknown'),
		    run_at = now() + make_interval(secs => coalesce(($3::float8[])[least(greatest(j.attempts, 1), cardinality($3::float8[]))], 0)),
		    finished_at = CASE WHEN j.attempts >= j.max_attempts THEN now() END,
		    lease_id = NULL, leased_by = NULL, lease_expires_at = NULL, updated_at = now()
		  FROM expired WHERE j.id = expired.id
		  RETURNING j.id, j.status`),

		// $1 queue, $2 id, $3 type, $4 job json, $5 reason, $6 attempts, $7 worker.
		insertDead: r(`INSERT INTO {{dead_jobs}} (queue, id, type, job, reason, attempts, worker) VALUES ($1, $2, $3, $4, $5, $6, nullif($7, ''))
		  ON CONFLICT (queue, id) DO UPDATE SET job = EXCLUDED.job, reason = EXCLUDED.reason, attempts = EXCLUDED.attempts,
		    worker = EXCLUDED.worker, failed_at = now()`),
		// $1 ids, $2 worker: dead-letter rows from the jobs table.
		insertDeadFromJob: r(`INSERT INTO {{dead_jobs}} (queue, id, type, job, reason, attempts, worker)
		  SELECT queue, id, type, jsonb_build_object('id', id, 'type', type, 'payload', payload, 'priority', priority,
		      'created_at', created_at, 'attempts', attempts, 'max_retries', max_attempts, 'metadata', metadata),
		    coalesce(last_error, 'dead'), attempts, nullif($2, '')
		  FROM {{jobs}} WHERE id = ANY($1) AND status = 'dead'
		  ON CONFLICT (queue, id) DO UPDATE SET job = EXCLUDED.job, reason = EXCLUDED.reason, attempts = EXCLUDED.attempts, failed_at = now()`),

		peek: r(`SELECT ` + jobColumns + ` FROM {{jobs}} WHERE queue = $1 AND status = 'queued' AND run_at <= now()
		  ORDER BY priority DESC, run_at, seq LIMIT 1`),
		lenDue:       r(`SELECT count(*) FROM {{jobs}} WHERE queue = $1 AND status = 'queued' AND run_at <= now()`),
		lenScheduled: r(`SELECT count(*) FROM {{jobs}} WHERE queue = $1 AND status = 'queued' AND run_at > now()`),
		listScheduled: r(`SELECT ` + jobColumns + ` FROM {{jobs}} WHERE queue = $1 AND status = 'queued' AND run_at > now()
		  ORDER BY run_at, seq LIMIT $2`),
		stats: r(`SELECT
		    count(*) FILTER (WHERE status = 'queued' AND run_at <= now()),
		    count(*) FILTER (WHERE status = 'queued' AND run_at > now()),
		    count(*) FILTER (WHERE status = 'leased'),
		    count(*) FILTER (WHERE status = 'leased' AND lease_expires_at < now()),
		    count(*) FILTER (WHERE status = 'succeeded'),
		    count(*) FILTER (WHERE status = 'dead'),
		    coalesce(extract(epoch FROM now() - min(run_at) FILTER (WHERE status = 'queued' AND run_at <= now())), 0)
		  FROM {{jobs}} WHERE queue = $1`),
		// $1 queue, $2 older-than seconds.
		purge: r(`DELETE FROM {{jobs}} WHERE queue = $1 AND status = 'succeeded' AND finished_at < now() - make_interval(secs => $2)`),

		deadList:   r(`SELECT id, type, job, reason, attempts, coalesce(worker, ''), failed_at FROM {{dead_jobs}} WHERE queue = $1 ORDER BY failed_at DESC, id LIMIT $2`),
		deadGet:    r(`SELECT job FROM {{dead_jobs}} WHERE queue = $1 AND id = $2 FOR UPDATE`),
		deadDelete: r(`DELETE FROM {{dead_jobs}} WHERE queue = $1 AND id = $2`),
		// $1 id: a dead job back to the queue with a fresh attempt budget.
		requeueDead: r(`UPDATE {{jobs}} SET status = 'queued', attempts = 0, run_at = now(), last_error = NULL, finished_at = NULL, updated_at = now()
		  WHERE id = $1 AND status = 'dead'`),
		jobGet: r(`SELECT ` + jobColumns + `, status, coalesce(last_error, ''), coalesce(leased_by, ''), lease_expires_at FROM {{jobs}} WHERE id = $1`),
	}
}

// claimSQL is the claim: pick the
// next due job with FOR UPDATE SKIP LOCKED, so concurrent workers never block
// on or double-claim a row, and lease it in the same statement.
func claimSQL(withTypes bool) string {
	typeFilter := ""
	if withTypes {
		typeFilter = " AND type = ANY($5)"
	}
	return `WITH next AS (
	    SELECT id FROM {{jobs}}
	    WHERE queue = $1 AND status = 'queued' AND run_at <= now()` + typeFilter + `
	    ORDER BY priority DESC, run_at, seq
	    LIMIT 1
	    FOR UPDATE SKIP LOCKED)
	  UPDATE {{jobs}} AS j SET status = 'leased', lease_id = $2, last_lease_id = $2, leased_by = $3,
	    leased_at = now(), heartbeat_at = now(), lease_expires_at = now() + make_interval(secs => $4),
	    attempts = j.attempts + 1, updated_at = now()
	  FROM next WHERE j.id = next.id
	  RETURNING j.id, j.type, j.payload, j.metadata, j.priority, j.attempts, j.max_attempts, j.run_at, j.created_at,
	    coalesce(j.idempotency_key, ''), j.lease_expires_at`
}

/* ───────────────────────── backoff and leases ───────────────────────── */

// DefaultBackoff is the default job retry schedule: 1 minute after the first failed attempt, 5 after the second, 15
// after every later one, each with ±20 % jitter.
func DefaultBackoff(attempts int) time.Duration {
	base := 15 * time.Minute
	switch {
	case attempts <= 1:
		base = time.Minute
	case attempts == 2:
		base = 5 * time.Minute
	}
	return jitter(base, 0.2)
}

// ExponentialBackoff returns a schedule of base·2^(n-1) capped at max with
// full jitter (integration deliveries use base 2 s, cap 5 min).
func ExponentialBackoff(base, max time.Duration) func(int) time.Duration {
	return func(attempts int) time.Duration {
		if attempts < 1 {
			attempts = 1
		}
		d := base
		for i := 1; i < attempts && d < max; i++ {
			d *= 2
		}
		if d > max {
			d = max
		}
		return time.Duration(rand.Int64N(int64(d) + 1))
	}
}

func jitter(d time.Duration, frac float64) time.Duration {
	f := 1 - frac + rand.Float64()*2*frac
	return time.Duration(float64(d) * f)
}

// backoffTable evaluates backoff for attempts 1..n (the reaper applies it per
// row in SQL).
func backoffTable(backoff func(int) time.Duration, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = backoff(i + 1).Seconds()
	}
	return out
}

// leaseExpired reports whether a lease that expires at expiresAt is reapable
// at now: a lease is reaped a grace period after its expiry (60 s lease +
// 30 s).
func leaseExpired(now, expiresAt time.Time, grace time.Duration) bool {
	return !expiresAt.IsZero() && now.After(expiresAt.Add(grace))
}

// heartbeatEvery is how often a holder renews a lease: a third of its
// duration, so two renewals can be lost before it lapses.
func heartbeatEvery(lease time.Duration) time.Duration {
	d := lease / 3
	if d < 100*time.Millisecond {
		d = 100 * time.Millisecond
	}
	return d
}

// cutError keeps last_error within its 4,096-character CHECK.
func cutError(s string) string {
	if r := []rune(s); len(r) > 4096 {
		return string(r[:4095]) + "…"
	}
	return s
}
