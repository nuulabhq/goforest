package idempotency

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

/* ───────────────────────── MemoryStore ───────────────────────── */

// MemoryStore is a thread-safe in-memory idempotency Store with TTL expiration.
type MemoryStore struct {
	mu      sync.Mutex
	records map[string]*Record
	now     func() time.Time
}

// NewMemoryStore constructs an in-memory idempotency Store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		records: make(map[string]*Record),
		now:     time.Now,
	}
}

func (m *MemoryStore) Acquire(_ context.Context, key, fingerprint string, lockTTL time.Duration) (*Record, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now().UTC()
	if rec, ok := m.records[key]; ok {
		if now.Before(rec.ExpiresAt) {
			return cloneRecord(rec), false, nil
		}
		delete(m.records, key)
	}
	m.records[key] = &Record{
		Key:         key,
		Fingerprint: fingerprint,
		Status:      StatusInFlight,
		CreatedAt:   now,
		ExpiresAt:   now.Add(lockTTL),
	}
	return nil, true, nil
}

func (m *MemoryStore) Complete(_ context.Context, rec *Record, responseTTL time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := cloneRecord(rec)
	now := m.now().UTC()
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = now
	}
	cp.Status = StatusCompleted
	cp.ExpiresAt = now.Add(responseTTL)
	m.records[cp.Key] = cp
	return nil
}

func (m *MemoryStore) Release(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.records, key)
	return nil
}

func cloneRecord(r *Record) *Record {
	if r == nil {
		return nil
	}
	cp := *r
	if r.Body != nil {
		cp.Body = append([]byte(nil), r.Body...)
	}
	if r.Headers != nil {
		cp.Headers = make(map[string][]string, len(r.Headers))
		for k, v := range r.Headers {
			cp.Headers[k] = append([]string(nil), v...)
		}
	}
	return &cp
}

/* ───────────────────────── RedisStore ───────────────────────── */

// RedisStore stores idempotency locks and receipts in Redis/Dragonfly using
// atomic SET NX PX for lock acquisition.
type RedisStore struct {
	client *redis.Client
	prefix string
}

// NewRedisStore creates a Redis-backed idempotency Store.
func NewRedisStore(client *redis.Client, keyPrefix ...string) *RedisStore {
	p := "forest:idempotency:"
	if len(keyPrefix) > 0 && keyPrefix[0] != "" {
		p = keyPrefix[0]
	}
	return &RedisStore{client: client, prefix: p}
}

func (r *RedisStore) Acquire(ctx context.Context, key, fingerprint string, lockTTL time.Duration) (*Record, bool, error) {
	now := time.Now().UTC()
	rec := &Record{
		Key:         key,
		Fingerprint: fingerprint,
		Status:      StatusInFlight,
		CreatedAt:   now,
		ExpiresAt:   now.Add(lockTTL),
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return nil, false, err
	}
	redisKey := r.prefix + key
	ok, err := r.client.SetNX(ctx, redisKey, b, lockTTL).Result()
	if err != nil {
		return nil, false, fmt.Errorf("idempotency: redis SetNX: %w", err)
	}
	if ok {
		return nil, true, nil
	}

	raw, err := r.client.Get(ctx, redisKey).Bytes()
	if errors.Is(err, redis.Nil) {
		// Expired between SetNX and Get: try once more.
		ok2, err2 := r.client.SetNX(ctx, redisKey, b, lockTTL).Result()
		if err2 != nil {
			return nil, false, err2
		}
		if ok2 {
			return nil, true, nil
		}
		raw, err = r.client.Get(ctx, redisKey).Bytes()
	}
	if err != nil {
		return nil, false, fmt.Errorf("idempotency: redis Get: %w", err)
	}
	var existing Record
	if err := json.Unmarshal(raw, &existing); err != nil {
		return nil, false, err
	}
	return &existing, false, nil
}

func (r *RedisStore) Complete(ctx context.Context, rec *Record, responseTTL time.Duration) error {
	cp := cloneRecord(rec)
	cp.Status = StatusCompleted
	cp.ExpiresAt = time.Now().UTC().Add(responseTTL)
	b, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	return r.client.Set(ctx, r.prefix+cp.Key, b, responseTTL).Err()
}

func (r *RedisStore) Release(ctx context.Context, key string) error {
	return r.client.Del(ctx, r.prefix+key).Err()
}

/* ───────────────────────── SQLStore ───────────────────────── */

// SQLStore persists idempotency locks and completed receipts in any SQL database
// (*sql.DB: PostgreSQL, SQLite, MySQL).
type SQLStore struct {
	db       *sql.DB
	table    string
	postgres bool
}

// NewSQLStore constructs a SQL-backed idempotency Store.
// Set postgres=true when using PostgreSQL ($1..$N placeholders); false uses `?` (SQLite/MySQL).
func NewSQLStore(db *sql.DB, postgres bool, table ...string) *SQLStore {
	tbl := "forest_idempotency_keys"
	if len(table) > 0 && table[0] != "" {
		tbl = table[0]
	}
	return &SQLStore{db: db, table: tbl, postgres: postgres}
}

// AutoMigrate creates the idempotency table if it does not already exist.
func (s *SQLStore) AutoMigrate(ctx context.Context) error {
	ddl := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
		idempotency_key TEXT PRIMARY KEY,
		fingerprint TEXT NOT NULL,
		status TEXT NOT NULL,
		status_code INTEGER NOT NULL DEFAULT 0,
		headers_json TEXT NOT NULL DEFAULT '{}',
		body BLOB,
		encrypted INTEGER NOT NULL DEFAULT 0,
		created_at TIMESTAMP NOT NULL,
		expires_at TIMESTAMP NOT NULL
	)`, s.table)
	if s.postgres {
		ddl = fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			idempotency_key TEXT PRIMARY KEY,
			fingerprint TEXT NOT NULL,
			status TEXT NOT NULL,
			status_code INTEGER NOT NULL DEFAULT 0,
			headers_json TEXT NOT NULL DEFAULT '{}',
			body BYTEA,
			encrypted BOOLEAN NOT NULL DEFAULT FALSE,
			created_at TIMESTAMPTZ NOT NULL,
			expires_at TIMESTAMPTZ NOT NULL
		)`, s.table)
	}
	_, err := s.db.ExecContext(ctx, ddl)
	return err
}

func (s *SQLStore) ph(i int) string {
	if s.postgres {
		return fmt.Sprintf("$%d", i)
	}
	return "?"
}

func (s *SQLStore) Acquire(ctx context.Context, key, fingerprint string, lockTTL time.Duration) (*Record, bool, error) {
	now := time.Now().UTC()
	exp := now.Add(lockTTL)

	// Clean up expired entry for this key first.
	_, _ = s.db.ExecContext(ctx,
		fmt.Sprintf("DELETE FROM %s WHERE idempotency_key = %s AND expires_at <= %s", s.table, s.ph(1), s.ph(2)),
		key, now,
	)

	insertQ := fmt.Sprintf(
		"INSERT INTO %s (idempotency_key, fingerprint, status, created_at, expires_at) VALUES (%s, %s, %s, %s, %s)",
		s.table, s.ph(1), s.ph(2), s.ph(3), s.ph(4), s.ph(5),
	)
	if _, err := s.db.ExecContext(ctx, insertQ, key, fingerprint, string(StatusInFlight), now, exp); err == nil {
		return nil, true, nil
	}

	// Primary key already exists -> load existing record.
	row := s.db.QueryRowContext(ctx,
		fmt.Sprintf("SELECT idempotency_key, fingerprint, status, status_code, headers_json, body, encrypted, created_at, expires_at FROM %s WHERE idempotency_key = %s", s.table, s.ph(1)),
		key,
	)
	var (
		rec         Record
		statusStr   string
		headersJSON string
		encBool     bool
	)
	if err := row.Scan(&rec.Key, &rec.Fingerprint, &statusStr, &rec.StatusCode, &headersJSON, &rec.Body, &encBool, &rec.CreatedAt, &rec.ExpiresAt); err != nil {
		return nil, false, fmt.Errorf("idempotency: sql scan existing: %w", err)
	}
	rec.Status = Status(statusStr)
	rec.Encrypted = encBool
	if headersJSON != "" {
		_ = json.Unmarshal([]byte(headersJSON), &rec.Headers)
	}
	return &rec, false, nil
}

func (s *SQLStore) Complete(ctx context.Context, rec *Record, responseTTL time.Duration) error {
	hdrBytes, _ := json.Marshal(rec.Headers)
	exp := time.Now().UTC().Add(responseTTL)
	q := fmt.Sprintf(
		"UPDATE %s SET status = %s, status_code = %s, headers_json = %s, body = %s, encrypted = %s, expires_at = %s WHERE idempotency_key = %s",
		s.table, s.ph(1), s.ph(2), s.ph(3), s.ph(4), s.ph(5), s.ph(6), s.ph(7),
	)
	_, err := s.db.ExecContext(ctx, q, string(StatusCompleted), rec.StatusCode, string(hdrBytes), rec.Body, rec.Encrypted, exp, rec.Key)
	return err
}

func (s *SQLStore) Release(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx,
		fmt.Sprintf("DELETE FROM %s WHERE idempotency_key = %s", s.table, s.ph(1)),
		key,
	)
	return err
}
