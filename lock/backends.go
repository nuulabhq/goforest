package lock

import (
	"context"
	"database/sql"
	"fmt"
	"hash/fnv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

/* ───────────────────────── MemoryStore ───────────────────────── */

type memEntry struct {
	owner     string
	fencing   uint64
	expiresAt time.Time
}

// MemoryStore is a thread-safe in-memory distributed lock Store with monotonic
// fencing tokens and TTL expiration.
type MemoryStore struct {
	mu      sync.Mutex
	locks   map[string]memEntry
	fencing atomic.Uint64
	now     func() time.Time
}

// NewMemoryStore constructs an in-memory lock Store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		locks: make(map[string]memEntry),
		now:   time.Now,
	}
}

func (m *MemoryStore) Acquire(_ context.Context, key, owner string, ttl time.Duration) (uint64, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	if ent, ok := m.locks[key]; ok && now.Before(ent.expiresAt) {
		return 0, false, nil
	}
	tok := m.fencing.Add(1)
	m.locks[key] = memEntry{owner: owner, fencing: tok, expiresAt: now.Add(ttl)}
	return tok, true, nil
}

func (m *MemoryStore) Extend(_ context.Context, key, owner string, ttl time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	ent, ok := m.locks[key]
	if !ok || !now.Before(ent.expiresAt) || ent.owner != owner {
		return false, nil
	}
	ent.expiresAt = now.Add(ttl)
	m.locks[key] = ent
	return true, nil
}

func (m *MemoryStore) Release(_ context.Context, key, owner string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ent, ok := m.locks[key]; ok && ent.owner == owner {
		delete(m.locks, key)
	}
	return nil
}

/* ───────────────────────── RedisStore ───────────────────────── */

var (
	redisAcquireScript = redis.NewScript(`
		if redis.call("SET", KEYS[1], ARGV[1], "NX", "PX", ARGV[2]) then
			return redis.call("INCR", KEYS[2])
		else
			return 0
		end
	`)
	redisExtendScript = redis.NewScript(`
		if redis.call("GET", KEYS[1]) == ARGV[1] then
			return redis.call("PEXPIRE", KEYS[1], ARGV[2])
		else
			return 0
		end
	`)
	redisReleaseScript = redis.NewScript(`
		if redis.call("GET", KEYS[1]) == ARGV[1] then
			return redis.call("DEL", KEYS[1])
		else
			return 0
		end
	`)
)

// RedisStore implements distributed locking with atomic Lua SET NX PX + monotonic
// Redis INCR fencing tokens and compare-and-delete / compare-and-pexpire scripts.
type RedisStore struct {
	client *redis.Client
	prefix string
}

// NewRedisStore creates a Redis-backed distributed lock Store.
func NewRedisStore(client *redis.Client, keyPrefix ...string) *RedisStore {
	p := "forest:lock:"
	if len(keyPrefix) > 0 && keyPrefix[0] != "" {
		p = keyPrefix[0]
	}
	return &RedisStore{client: client, prefix: p}
}

func (r *RedisStore) Acquire(ctx context.Context, key, owner string, ttl time.Duration) (uint64, bool, error) {
	lockKey := r.prefix + key
	fenceKey := r.prefix + "fence:" + key
	res, err := redisAcquireScript.Run(ctx, r.client, []string{lockKey, fenceKey}, owner, ttl.Milliseconds()).Int64()
	if err != nil {
		return 0, false, fmt.Errorf("lock: redis acquire: %w", err)
	}
	if res <= 0 {
		return 0, false, nil
	}
	return uint64(res), true, nil
}

func (r *RedisStore) Extend(ctx context.Context, key, owner string, ttl time.Duration) (bool, error) {
	res, err := redisExtendScript.Run(ctx, r.client, []string{r.prefix + key}, owner, ttl.Milliseconds()).Int64()
	if err != nil {
		return false, fmt.Errorf("lock: redis extend: %w", err)
	}
	return res == 1, nil
}

func (r *RedisStore) Release(ctx context.Context, key, owner string) error {
	_, err := redisReleaseScript.Run(ctx, r.client, []string{r.prefix + key}, owner).Result()
	return err
}

/* ───────────────────────── SQLStore (Table Leases + Monotonic Fencing) ───────────────────────── */

// SQLStore persists distributed lock leases and monotonic fencing tokens in any
// SQL database (*sql.DB: PostgreSQL, SQLite, MySQL).
type SQLStore struct {
	db       *sql.DB
	table    string
	postgres bool
}

// NewSQLStore constructs a SQL-backed distributed lock Store.
func NewSQLStore(db *sql.DB, postgres bool, table ...string) *SQLStore {
	tbl := "forest_locks"
	if len(table) > 0 && table[0] != "" {
		tbl = table[0]
	}
	return &SQLStore{db: db, table: tbl, postgres: postgres}
}

// AutoMigrate creates the distributed locks table.
func (s *SQLStore) AutoMigrate(ctx context.Context) error {
	tsType := "TIMESTAMP"
	if s.postgres {
		tsType = "TIMESTAMPTZ"
	}
	ddl := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
		lock_key TEXT PRIMARY KEY,
		owner TEXT NOT NULL,
		fencing_token BIGINT NOT NULL DEFAULT 1,
		expires_at %s NOT NULL
	)`, s.table, tsType)
	_, err := s.db.ExecContext(ctx, ddl)
	return err
}

func (s *SQLStore) ph(i int) string {
	if s.postgres {
		return fmt.Sprintf("$%d", i)
	}
	return "?"
}

func (s *SQLStore) Acquire(ctx context.Context, key, owner string, ttl time.Duration) (uint64, bool, error) {
	now := time.Now().UTC()
	exp := now.Add(ttl)

	if s.postgres {
		q := fmt.Sprintf(`
			INSERT INTO %s (lock_key, owner, fencing_token, expires_at)
			VALUES ($1, $2, 1, $3)
			ON CONFLICT (lock_key) DO UPDATE
			SET owner = EXCLUDED.owner,
			    fencing_token = %s.fencing_token + 1,
			    expires_at = EXCLUDED.expires_at
			WHERE %s.expires_at <= $4
			RETURNING fencing_token`, s.table, s.table, s.table)
		var tok uint64
		err := s.db.QueryRowContext(ctx, q, key, owner, exp, now).Scan(&tok)
		if err == sql.ErrNoRows {
			return 0, false, nil
		}
		if err != nil {
			return 0, false, err
		}
		return tok, true, nil
	}

	// SQLite / MySQL transactional acquire preserving monotonic fencing token.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback() }()

	var curOwner string
	var curFence uint64
	var curExp time.Time
	err = tx.QueryRowContext(ctx,
		fmt.Sprintf("SELECT owner, fencing_token, expires_at FROM %s WHERE lock_key = ?", s.table), key,
	).Scan(&curOwner, &curFence, &curExp)

	switch err {
	case sql.ErrNoRows:
		if _, err := tx.ExecContext(ctx,
			fmt.Sprintf("INSERT INTO %s (lock_key, owner, fencing_token, expires_at) VALUES (?, ?, 1, ?)", s.table),
			key, owner, exp,
		); err != nil {
			return 0, false, nil // Lost race against concurrent inserter.
		}
		if err := tx.Commit(); err != nil {
			return 0, false, err
		}
		return 1, true, nil
	case nil:
		if curExp.After(now) {
			return 0, false, nil
		}
		nextFence := curFence + 1
		res, err := tx.ExecContext(ctx,
			fmt.Sprintf("UPDATE %s SET owner = ?, fencing_token = ?, expires_at = ? WHERE lock_key = ? AND expires_at <= ?", s.table),
			owner, nextFence, exp, key, now,
		)
		if err != nil {
			return 0, false, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return 0, false, nil
		}
		if err := tx.Commit(); err != nil {
			return 0, false, err
		}
		return nextFence, true, nil
	default:
		return 0, false, err
	}
}

func (s *SQLStore) Extend(ctx context.Context, key, owner string, ttl time.Duration) (bool, error) {
	now := time.Now().UTC()
	exp := now.Add(ttl)
	q := fmt.Sprintf(
		"UPDATE %s SET expires_at = %s WHERE lock_key = %s AND owner = %s AND expires_at > %s",
		s.table, s.ph(1), s.ph(2), s.ph(3), s.ph(4),
	)
	res, err := s.db.ExecContext(ctx, q, exp, key, owner, now)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *SQLStore) Release(ctx context.Context, key, owner string) error {
	// Keep the row with expires_at in the past so fencing_token stays monotonic
	// across subsequent acquisitions of the same key!
	past := time.Unix(0, 0).UTC()
	q := fmt.Sprintf(
		"UPDATE %s SET expires_at = %s WHERE lock_key = %s AND owner = %s",
		s.table, s.ph(1), s.ph(2), s.ph(3),
	)
	_, err := s.db.ExecContext(ctx, q, past, key, owner)
	return err
}

/* ───────────────────────── PostgresAdvisoryStore ───────────────────────── */

// PostgresAdvisoryStore uses native PostgreSQL session-level advisory locks
// (`pg_try_advisory_lock` / `pg_advisory_unlock`) pinned to a dedicated *sql.Conn
// per held lock, automatically releasing if the DB connection drops.
type PostgresAdvisoryStore struct {
	db      *sql.DB
	mu      sync.Mutex
	conns   map[string]*sql.Conn
	fencing atomic.Uint64
}

// NewPostgresAdvisoryStore creates a PostgreSQL advisory-lock Store.
func NewPostgresAdvisoryStore(db *sql.DB) *PostgresAdvisoryStore {
	return &PostgresAdvisoryStore{
		db:    db,
		conns: make(map[string]*sql.Conn),
	}
}

func advisoryHash(key string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(key))
	return int64(h.Sum64())
}

func (p *PostgresAdvisoryStore) Acquire(ctx context.Context, key, owner string, _ time.Duration) (uint64, bool, error) {
	conn, err := p.db.Conn(ctx)
	if err != nil {
		return 0, false, err
	}
	var acquired bool
	if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1)", advisoryHash(key)).Scan(&acquired); err != nil {
		_ = conn.Close()
		return 0, false, err
	}
	if !acquired {
		_ = conn.Close()
		return 0, false, nil
	}
	p.mu.Lock()
	p.conns[key+"\x00"+owner] = conn
	p.mu.Unlock()
	return p.fencing.Add(1), true, nil
}

func (p *PostgresAdvisoryStore) Extend(ctx context.Context, key, owner string, _ time.Duration) (bool, error) {
	p.mu.Lock()
	conn, ok := p.conns[key+"\x00"+owner]
	p.mu.Unlock()
	if !ok {
		return false, nil
	}
	// Verify the pinned PostgreSQL session is still alive.
	if err := conn.PingContext(ctx); err != nil {
		return false, nil
	}
	return true, nil
}

func (p *PostgresAdvisoryStore) Release(ctx context.Context, key, owner string) error {
	p.mu.Lock()
	conn, ok := p.conns[key+"\x00"+owner]
	delete(p.conns, key+"\x00"+owner)
	p.mu.Unlock()
	if !ok {
		return nil
	}
	var unlocked bool
	_ = conn.QueryRowContext(ctx, "SELECT pg_advisory_unlock($1)", advisoryHash(key)).Scan(&unlocked)
	return conn.Close()
}
