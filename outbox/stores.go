package outbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"
)

/* ───────────────────────── MemoryStore ───────────────────────── */

// MemoryStore is a thread-safe in-memory outbox Store with lease expiration and DLQ support.
type MemoryStore struct {
	mu       sync.Mutex
	messages map[string]*Message
	now      func() time.Time
}

// NewMemoryStore constructs an in-memory outbox Store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		messages: make(map[string]*Message),
		now:      time.Now,
	}
}

func (m *MemoryStore) Enqueue(_ context.Context, msg *Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := cloneMessage(msg)
	if cp.ID == "" {
		cp.ID = newOutboxID()
	}
	if cp.Status == "" {
		cp.Status = StatusPending
	}
	if cp.MaxAttempts <= 0 {
		cp.MaxAttempts = 5
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = m.now().UTC()
	}
	if cp.NextAttemptAt.IsZero() {
		cp.NextAttemptAt = cp.CreatedAt
	}
	m.messages[cp.ID] = cp
	return nil
}

func (m *MemoryStore) ClaimBatch(_ context.Context, limit int, leaseTTL time.Duration) ([]*Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now().UTC()

	var eligible []*Message
	for _, msg := range m.messages {
		switch msg.Status {
		case StatusPending:
			if !msg.NextAttemptAt.After(now) {
				eligible = append(eligible, msg)
			}
		case StatusProcessing:
			if msg.LeaseUntil != nil && !msg.LeaseUntil.After(now) {
				// Lease expired (crashed worker) -> reclaim.
				eligible = append(eligible, msg)
			}
		}
	}
	sort.Slice(eligible, func(i, j int) bool {
		return eligible[i].CreatedAt.Before(eligible[j].CreatedAt)
	})
	if limit > 0 && len(eligible) > limit {
		eligible = eligible[:limit]
	}

	lease := now.Add(leaseTTL)
	out := make([]*Message, 0, len(eligible))
	for _, msg := range eligible {
		msg.Status = StatusProcessing
		msg.Attempts++
		l := lease
		msg.LeaseUntil = &l
		out = append(out, cloneMessage(msg))
	}
	return out, nil
}

func (m *MemoryStore) MarkPublished(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	msg, ok := m.messages[id]
	if !ok {
		return ErrMessageNotFound
	}
	now := m.now().UTC()
	msg.Status = StatusPublished
	msg.LeaseUntil = nil
	msg.PublishedAt = &now
	return nil
}

func (m *MemoryStore) MarkFailed(_ context.Context, id string, errMsg string, nextAttempt time.Time, dead bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	msg, ok := m.messages[id]
	if !ok {
		return ErrMessageNotFound
	}
	msg.LastError = errMsg
	msg.LeaseUntil = nil
	if dead {
		msg.Status = StatusDead
	} else {
		msg.Status = StatusPending
		msg.NextAttemptAt = nextAttempt
	}
	return nil
}

func (m *MemoryStore) ListDead(_ context.Context, limit int) ([]*Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*Message
	for _, msg := range m.messages {
		if msg.Status == StatusDead {
			out = append(out, cloneMessage(msg))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *MemoryStore) ReplayDead(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	msg, ok := m.messages[id]
	if !ok {
		return ErrMessageNotFound
	}
	msg.Status = StatusPending
	msg.Attempts = 0
	msg.LastError = ""
	msg.LeaseUntil = nil
	msg.NextAttemptAt = m.now().UTC()
	return nil
}

// Get retrieves a message snapshot by ID (helpful for inspections & tests).
func (m *MemoryStore) Get(id string) (*Message, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	msg, ok := m.messages[id]
	if !ok {
		return nil, false
	}
	return cloneMessage(msg), true
}

func cloneMessage(m *Message) *Message {
	if m == nil {
		return nil
	}
	cp := *m
	if m.Payload != nil {
		cp.Payload = append(json.RawMessage(nil), m.Payload...)
	}
	if m.Headers != nil {
		cp.Headers = make(map[string]string, len(m.Headers))
		for k, v := range m.Headers {
			cp.Headers[k] = v
		}
	}
	if m.LeaseUntil != nil {
		t := *m.LeaseUntil
		cp.LeaseUntil = &t
	}
	if m.PublishedAt != nil {
		t := *m.PublishedAt
		cp.PublishedAt = &t
	}
	return &cp
}

/* ───────────────────────── SQLStore ───────────────────────── */

// SQLExecutor is implemented by both *sql.DB and *sql.Tx so callers can insert
// outbox events atomically inside any database transaction.
type SQLExecutor interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// SQLStore persists outbox messages in PostgreSQL (using FOR UPDATE SKIP LOCKED),
// SQLite, or MySQL via *sql.DB / *sql.Tx.
type SQLStore struct {
	db       *sql.DB
	table    string
	postgres bool
}

// NewSQLStore constructs a SQL-backed outbox Store.
func NewSQLStore(db *sql.DB, postgres bool, table ...string) *SQLStore {
	tbl := "forest_outbox"
	if len(table) > 0 && table[0] != "" {
		tbl = table[0]
	}
	return &SQLStore{db: db, table: tbl, postgres: postgres}
}

// AutoMigrate creates the outbox table and delivery index if they do not exist.
func (s *SQLStore) AutoMigrate(ctx context.Context) error {
	var ddl string
	if s.postgres {
		ddl = fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			id TEXT PRIMARY KEY,
			topic TEXT NOT NULL,
			msg_key TEXT NOT NULL DEFAULT '',
			payload JSONB NOT NULL,
			headers_json TEXT NOT NULL DEFAULT '{}',
			status TEXT NOT NULL DEFAULT 'pending',
			attempts INTEGER NOT NULL DEFAULT 0,
			max_attempts INTEGER NOT NULL DEFAULT 5,
			next_attempt_at TIMESTAMPTZ NOT NULL,
			lease_until TIMESTAMPTZ,
			last_error TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMPTZ NOT NULL,
			published_at TIMESTAMPTZ
		)`, s.table)
	} else {
		ddl = fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
			id TEXT PRIMARY KEY,
			topic TEXT NOT NULL,
			msg_key TEXT NOT NULL DEFAULT '',
			payload TEXT NOT NULL,
			headers_json TEXT NOT NULL DEFAULT '{}',
			status TEXT NOT NULL DEFAULT 'pending',
			attempts INTEGER NOT NULL DEFAULT 0,
			max_attempts INTEGER NOT NULL DEFAULT 5,
			next_attempt_at TIMESTAMP NOT NULL,
			lease_until TIMESTAMP,
			last_error TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMP NOT NULL,
			published_at TIMESTAMP
		)`, s.table)
	}
	if _, err := s.db.ExecContext(ctx, ddl); err != nil {
		return err
	}
	idx := fmt.Sprintf("CREATE INDEX IF NOT EXISTS idx_%s_status_next ON %s (status, next_attempt_at)", s.table, s.table)
	_, err := s.db.ExecContext(ctx, idx)
	return err
}

func (s *SQLStore) ph(i int) string {
	if s.postgres {
		return fmt.Sprintf("$%d", i)
	}
	return "?"
}

// Enqueue inserts msg using the root *sql.DB.
func (s *SQLStore) Enqueue(ctx context.Context, msg *Message) error {
	return s.EnqueueExec(ctx, s.db, msg)
}

// EnqueueTx atomically writes msg inside an active *sql.Tx alongside business mutations.
func (s *SQLStore) EnqueueTx(ctx context.Context, tx *sql.Tx, msg *Message) error {
	return s.EnqueueExec(ctx, tx, msg)
}

// EnqueueExec writes msg using any SQLExecutor (*sql.DB, *sql.Tx, or ORM tx handle).
func (s *SQLStore) EnqueueExec(ctx context.Context, exec SQLExecutor, msg *Message) error {
	if msg.ID == "" {
		msg.ID = newOutboxID()
	}
	now := time.Now().UTC()
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = now
	}
	if msg.NextAttemptAt.IsZero() {
		msg.NextAttemptAt = now
	}
	if msg.MaxAttempts <= 0 {
		msg.MaxAttempts = 5
	}
	if msg.Status == "" {
		msg.Status = StatusPending
	}
	hdrs := "{}"
	if len(msg.Headers) > 0 {
		if b, err := json.Marshal(msg.Headers); err == nil {
			hdrs = string(b)
		}
	}
	q := fmt.Sprintf(
		`INSERT INTO %s (id, topic, msg_key, payload, headers_json, status, attempts, max_attempts, next_attempt_at, created_at)
		 VALUES (%s, %s, %s, %s, %s, %s, %s, %s, %s, %s)`,
		s.table, s.ph(1), s.ph(2), s.ph(3), s.ph(4), s.ph(5), s.ph(6), s.ph(7), s.ph(8), s.ph(9), s.ph(10),
	)
	_, err := exec.ExecContext(ctx, q,
		msg.ID, msg.Topic, msg.Key, string(msg.Payload), hdrs,
		string(msg.Status), msg.Attempts, msg.MaxAttempts, msg.NextAttemptAt, msg.CreatedAt,
	)
	return err
}

func (s *SQLStore) ClaimBatch(ctx context.Context, limit int, leaseTTL time.Duration) ([]*Message, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	leaseUntil := now.Add(leaseTTL)

	var selectQ string
	if s.postgres {
		selectQ = fmt.Sprintf(
			`SELECT id, topic, msg_key, payload, headers_json, attempts, max_attempts, created_at
			 FROM %s
			 WHERE (status = 'pending' AND next_attempt_at <= $1)
			    OR (status = 'processing' AND lease_until <= $1)
			 ORDER BY created_at ASC
			 LIMIT $2
			 FOR UPDATE SKIP LOCKED`, s.table,
		)
	} else {
		selectQ = fmt.Sprintf(
			`SELECT id, topic, msg_key, payload, headers_json, attempts, max_attempts, created_at
			 FROM %s
			 WHERE (status = 'pending' AND next_attempt_at <= ?)
			    OR (status = 'processing' AND lease_until <= ?)
			 ORDER BY created_at ASC
			 LIMIT ?`, s.table,
		)
	}

	var rows *sql.Rows
	if s.postgres {
		rows, err = tx.QueryContext(ctx, selectQ, now, limit)
	} else {
		rows, err = tx.QueryContext(ctx, selectQ, now, now, limit)
	}
	if err != nil {
		return nil, err
	}

	var batch []*Message
	for rows.Next() {
		var (
			msg     Message
			payload string
			hdrs    string
		)
		if err := rows.Scan(&msg.ID, &msg.Topic, &msg.Key, &payload, &hdrs, &msg.Attempts, &msg.MaxAttempts, &msg.CreatedAt); err != nil {
			_ = rows.Close()
			return nil, err
		}
		msg.Payload = json.RawMessage(payload)
		if hdrs != "" {
			_ = json.Unmarshal([]byte(hdrs), &msg.Headers)
		}
		msg.Status = StatusProcessing
		msg.Attempts++
		lu := leaseUntil
		msg.LeaseUntil = &lu
		batch = append(batch, &msg)
	}
	_ = rows.Close()

	updQ := fmt.Sprintf(
		"UPDATE %s SET status = %s, attempts = %s, lease_until = %s WHERE id = %s",
		s.table, s.ph(1), s.ph(2), s.ph(3), s.ph(4),
	)
	for _, m := range batch {
		if _, err := tx.ExecContext(ctx, updQ, string(StatusProcessing), m.Attempts, leaseUntil, m.ID); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return batch, nil
}

func (s *SQLStore) MarkPublished(ctx context.Context, id string) error {
	now := time.Now().UTC()
	q := fmt.Sprintf(
		"UPDATE %s SET status = %s, lease_until = NULL, published_at = %s WHERE id = %s",
		s.table, s.ph(1), s.ph(2), s.ph(3),
	)
	_, err := s.db.ExecContext(ctx, q, string(StatusPublished), now, id)
	return err
}

func (s *SQLStore) MarkFailed(ctx context.Context, id string, errMsg string, nextAttempt time.Time, dead bool) error {
	status := StatusPending
	if dead {
		status = StatusDead
	}
	q := fmt.Sprintf(
		"UPDATE %s SET status = %s, last_error = %s, next_attempt_at = %s, lease_until = NULL WHERE id = %s",
		s.table, s.ph(1), s.ph(2), s.ph(3), s.ph(4),
	)
	_, err := s.db.ExecContext(ctx, q, string(status), errMsg, nextAttempt, id)
	return err
}

func (s *SQLStore) ListDead(ctx context.Context, limit int) ([]*Message, error) {
	if limit <= 0 {
		limit = 100
	}
	q := fmt.Sprintf(
		"SELECT id, topic, msg_key, payload, headers_json, attempts, max_attempts, last_error, created_at FROM %s WHERE status = %s ORDER BY created_at ASC LIMIT %s",
		s.table, s.ph(1), s.ph(2),
	)
	rows, err := s.db.QueryContext(ctx, q, string(StatusDead), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Message
	for rows.Next() {
		var (
			msg     Message
			payload string
			hdrs    string
		)
		if err := rows.Scan(&msg.ID, &msg.Topic, &msg.Key, &payload, &hdrs, &msg.Attempts, &msg.MaxAttempts, &msg.LastError, &msg.CreatedAt); err != nil {
			return nil, err
		}
		msg.Status = StatusDead
		msg.Payload = json.RawMessage(payload)
		if hdrs != "" {
			_ = json.Unmarshal([]byte(hdrs), &msg.Headers)
		}
		out = append(out, &msg)
	}
	return out, rows.Err()
}

func (s *SQLStore) ReplayDead(ctx context.Context, id string) error {
	now := time.Now().UTC()
	q := fmt.Sprintf(
		"UPDATE %s SET status = %s, attempts = 0, last_error = '', lease_until = NULL, next_attempt_at = %s WHERE id = %s AND status = %s",
		s.table, s.ph(1), s.ph(2), s.ph(3), s.ph(4),
	)
	res, err := s.db.ExecContext(ctx, q, string(StatusPending), now, id, string(StatusDead))
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrMessageNotFound
	}
	return nil
}
