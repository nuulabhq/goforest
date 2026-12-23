package outbox

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"time"
)

// InboxStore tracks processed message IDs per consumer to guarantee effectively-once
// message handling under at-least-once broker delivery.
type InboxStore interface {
	// RecordIfNew records (consumer, messageID) atomically and returns true if new,
	// or false if this consumer has already processed messageID.
	RecordIfNew(ctx context.Context, consumer, messageID string) (isNew bool, err error)
	// Delete removes the record (invoked if handler execution fails so redelivery can retry).
	Delete(ctx context.Context, consumer, messageID string) error
}

// Inbox guarantees at-most-once execution of consumer side effects per message ID.
type Inbox struct {
	store InboxStore
}

// NewInbox creates a consumer Inbox backed by store (defaults to NewMemoryInboxStore()).
func NewInbox(store InboxStore) *Inbox {
	if store == nil {
		store = NewMemoryInboxStore()
	}
	return &Inbox{store: store}
}

// ProcessOnce runs fn strictly once for (consumer, messageID).
// Returns (true, nil) if fn ran and succeeded, (false, nil) if messageID was a duplicate,
// or (false, err) if fn failed (releasing the inbox entry so the broker can safely retry).
func (in *Inbox) ProcessOnce(ctx context.Context, consumer, messageID string, fn func(context.Context) error) (bool, error) {
	isNew, err := in.store.RecordIfNew(ctx, consumer, messageID)
	if err != nil {
		return false, err
	}
	if !isNew {
		return false, nil
	}
	if err := fn(ctx); err != nil {
		_ = in.store.Delete(ctx, consumer, messageID)
		return false, err
	}
	return true, nil
}

/* ───────────────────────── MemoryInboxStore ───────────────────────── */

// MemoryInboxStore is a thread-safe in-memory InboxStore.
type MemoryInboxStore struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

// NewMemoryInboxStore constructs an in-memory InboxStore.
func NewMemoryInboxStore() *MemoryInboxStore {
	return &MemoryInboxStore{seen: make(map[string]time.Time)}
}

func (m *MemoryInboxStore) RecordIfNew(_ context.Context, consumer, messageID string) (bool, error) {
	k := consumer + "\x00" + messageID
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.seen[k]; exists {
		return false, nil
	}
	m.seen[k] = time.Now().UTC()
	return true, nil
}

func (m *MemoryInboxStore) Delete(_ context.Context, consumer, messageID string) error {
	k := consumer + "\x00" + messageID
	m.mu.Lock()
	delete(m.seen, k)
	m.mu.Unlock()
	return nil
}

/* ───────────────────────── SQLInboxStore ───────────────────────── */

// SQLInboxStore persists processed consumer message IDs in PostgreSQL, SQLite, or MySQL.
type SQLInboxStore struct {
	db       *sql.DB
	table    string
	postgres bool
}

// NewSQLInboxStore creates a SQL-backed InboxStore.
func NewSQLInboxStore(db *sql.DB, postgres bool, table ...string) *SQLInboxStore {
	tbl := "forest_inbox"
	if len(table) > 0 && table[0] != "" {
		tbl = table[0]
	}
	return &SQLInboxStore{db: db, table: tbl, postgres: postgres}
}

// AutoMigrate creates the inbox deduplication table.
func (s *SQLInboxStore) AutoMigrate(ctx context.Context) error {
	tsType := "TIMESTAMP"
	if s.postgres {
		tsType = "TIMESTAMPTZ"
	}
	ddl := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
		consumer TEXT NOT NULL,
		message_id TEXT NOT NULL,
		processed_at %s NOT NULL,
		PRIMARY KEY (consumer, message_id)
	)`, s.table, tsType)
	_, err := s.db.ExecContext(ctx, ddl)
	return err
}

func (s *SQLInboxStore) ph(i int) string {
	if s.postgres {
		return fmt.Sprintf("$%d", i)
	}
	return "?"
}

func (s *SQLInboxStore) RecordIfNew(ctx context.Context, consumer, messageID string) (bool, error) {
	var q string
	if s.postgres {
		q = fmt.Sprintf(
			"INSERT INTO %s (consumer, message_id, processed_at) VALUES ($1, $2, $3) ON CONFLICT (consumer, message_id) DO NOTHING",
			s.table,
		)
	} else {
		q = fmt.Sprintf(
			"INSERT OR IGNORE INTO %s (consumer, message_id, processed_at) VALUES (?, ?, ?)",
			s.table,
		)
	}
	res, err := s.db.ExecContext(ctx, q, consumer, messageID, time.Now().UTC())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *SQLInboxStore) Delete(ctx context.Context, consumer, messageID string) error {
	q := fmt.Sprintf("DELETE FROM %s WHERE consumer = %s AND message_id = %s", s.table, s.ph(1), s.ph(2))
	_, err := s.db.ExecContext(ctx, q, consumer, messageID)
	return err
}
