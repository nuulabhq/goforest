package services

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"
)

// SQLSessionStore keeps shared session state in forest_sdk_sessions. All
// replicas must use the same namespace and a connection to the writable
// primary. Replica lag can otherwise make a revoked credential appear valid.
type SQLSessionStore struct {
	db                        *sql.DB
	dialect, namespace, clock string
}

// NewSQLSessionStore accepts sqlite, postgres and mysql. The caller owns the
// pool. Run AutoMigrate explicitly before starting application replicas.
func NewSQLSessionStore(db *sql.DB, dialect, namespace string) (*SQLSessionStore, error) {
	if db == nil {
		return nil, errors.New("a database is required for SQL sessions")
	}
	if err := validateSessionNamespace(namespace); err != nil {
		return nil, err
	}
	s := &SQLSessionStore{db: db, dialect: dialect, namespace: namespace}
	// Use the primary's clock for expiration on every application replica.
	switch dialect {
	case "sqlite":
		s.clock = "CAST(unixepoch('subsec') * 1000 AS INTEGER)"
	case "postgres":
		s.clock = "CAST(EXTRACT(EPOCH FROM statement_timestamp()) * 1000 AS BIGINT)"
	case "mysql":
		s.clock = "CAST(UNIX_TIMESTAMP(CURRENT_TIMESTAMP(3)) * 1000 AS SIGNED)"
	default:
		return nil, errors.New("SQL sessions require sqlite, postgres or mysql")
	}
	return s, nil
}

// Database errors can include connection settings or the full failed row.
func sessionDBError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New("SQL session store unavailable")
}

// AutoMigrate creates the session table and per-namespace expiration index.
// Opaque payloads and keys must compare byte for byte on every dialect.
func (s *SQLSessionStore) AutoMigrate(ctx context.Context) error {
	key, blob := "TEXT", "BLOB"
	index := "CREATE INDEX IF NOT EXISTS forest_sdk_sessions_expiry ON forest_sdk_sessions(namespace, expires_at, session_key)"
	inline, engine := "", ""
	switch s.dialect {
	case "postgres":
		key, blob = `VARCHAR(128) COLLATE "C"`, "BYTEA"
	case "mysql":
		key, blob = "VARBINARY(128)", "MEDIUMBLOB"
		inline, engine = ", INDEX forest_sdk_sessions_expiry(namespace, expires_at, session_key)", " ENGINE=InnoDB"
		index = ""
	}
	ddl := `CREATE TABLE IF NOT EXISTS forest_sdk_sessions (
		namespace ` + key + ` NOT NULL,
		session_key ` + key + ` NOT NULL,
		payload ` + blob + ` NOT NULL,
		expires_at BIGINT NOT NULL,
		revision SMALLINT NOT NULL DEFAULT 0,
		PRIMARY KEY (namespace, session_key)` + inline + `
	)` + engine
	if _, err := s.db.ExecContext(ctx, ddl); err != nil {
		return errors.New("cannot create SQL session table")
	}
	if index != "" {
		if _, err := s.db.ExecContext(ctx, index); err != nil {
			return errors.New("cannot create SQL session expiration index")
		}
	}
	return s.Ping(ctx)
}

// Ping checks the migrated schema and runtime privileges with a short-lived
// insert, update, read and delete probe in the configured namespace.
func (s *SQLSessionStore) Ping(ctx context.Context) error {
	return pingSessionStore(ctx, s)
}

// query substitutes only fixed SQL fragments. Caller values stay bound.
func (s *SQLSessionStore) query(q string) string {
	return sessionSQL(s.dialect, strings.ReplaceAll(q, "@now", s.clock))
}

func sessionSQL(dialect, q string) string {
	if dialect == "postgres" {
		for i := 1; strings.Contains(q, "?"); i++ {
			q = strings.Replace(q, "?", "$"+strconv.Itoa(i), 1)
		}
	}
	return q
}

// Get returns nil for an absent or expired key.
func (s *SQLSessionStore) Get(ctx context.Context, key string) ([]byte, error) {
	if err := validateSessionKey(key); err != nil {
		return nil, err
	}
	var data []byte
	err := s.db.QueryRowContext(ctx, s.query(`SELECT payload FROM forest_sdk_sessions
		WHERE namespace = ? AND session_key = ? AND expires_at > @now`), s.namespace, key).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil || len(data) == 0 || len(data) > maxSessionValue {
		return nil, sessionDBError(ctx)
	}
	return data, nil
}

// CompareAndSwap creates a record when old is nil, deletes a matching record
// when next is nil, or replaces the live record only if its bytes still match.
func (s *SQLSessionStore) CompareAndSwap(ctx context.Context, key string, old, next []byte, ttl time.Duration) (bool, error) {
	if err := validateSessionSwap(key, old, next, ttl); err != nil {
		return false, err
	}
	ms := ttl.Milliseconds()
	if ttl%time.Millisecond > 0 {
		ms++
	}
	var result sql.Result
	var err error
	switch {
	case next == nil:
		result, err = s.db.ExecContext(ctx, s.query(`DELETE FROM forest_sdk_sessions
			WHERE namespace = ? AND session_key = ? AND expires_at > @now AND payload = ?`), s.namespace, key, old)
	case old != nil:
		// Toggling one bit ensures that MySQL reports a successful CAS even
		// when both the payload and rounded expiration remain identical.
		result, err = s.db.ExecContext(ctx, s.query(`UPDATE forest_sdk_sessions
			SET payload = ?, expires_at = @now + ?, revision = 1 - revision
			WHERE namespace = ? AND session_key = ? AND expires_at > @now AND payload = ?`), next, ms, s.namespace, key, old)
	case s.dialect == "mysql":
		return s.createMySQL(ctx, key, next, ms)
	default:
		result, err = s.db.ExecContext(ctx, s.query(`INSERT INTO forest_sdk_sessions (namespace, session_key, payload, expires_at)
			VALUES (?, ?, ?, @now + ?)
			ON CONFLICT (namespace, session_key) DO UPDATE
			SET payload = excluded.payload, expires_at = excluded.expires_at
			WHERE forest_sdk_sessions.expires_at <= @now`), s.namespace, key, next, ms)
	}
	if err != nil {
		return false, sessionDBError(ctx)
	}
	n, err := result.RowsAffected()
	if err != nil || n > 1 {
		return false, sessionDBError(ctx)
	}
	return n == 1, nil
}

// MySQL's clientFoundRows option can make a no-op upsert indistinguishable
// from a successful insert. Lock the key by upserting an expired placeholder
// and let the conditional UPDATE decide the winner under that same lock.
func (s *SQLSessionStore) createMySQL(ctx context.Context, key string, next []byte, ms int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, sessionDBError(ctx)
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO forest_sdk_sessions (namespace, session_key, payload, expires_at)
		VALUES (?, ?, X'00', 0) ON DUPLICATE KEY UPDATE session_key = session_key`, s.namespace, key)
	if err != nil {
		return false, sessionDBError(ctx)
	}
	r, err := tx.ExecContext(ctx, s.query(`UPDATE forest_sdk_sessions SET payload = ?, expires_at = @now + ?
		WHERE namespace = ? AND session_key = ? AND expires_at <= @now`), next, ms, s.namespace, key)
	if err != nil {
		return false, sessionDBError(ctx)
	}
	n, err := r.RowsAffected()
	if err != nil || n > 1 || tx.Commit() != nil {
		return false, sessionDBError(ctx)
	}
	return n == 1, nil
}

// Cleanup deletes at most limit expired records (1–10,000) in this namespace.
// Schedule it periodically. Expired records are unusable even before cleanup.
func (s *SQLSessionStore) Cleanup(ctx context.Context, limit int) (int64, error) {
	if limit < 1 || limit > 10000 {
		return 0, errors.New("SQL session cleanup limit must be between 1 and 10000")
	}
	q := `DELETE FROM forest_sdk_sessions WHERE namespace = ? AND expires_at <= @now`
	args := []any{s.namespace}
	if s.dialect == "mysql" {
		q += " ORDER BY expires_at, session_key LIMIT ?"
	} else {
		q += ` AND session_key IN (SELECT session_key FROM forest_sdk_sessions
			WHERE namespace = ? AND expires_at <= @now ORDER BY expires_at, session_key LIMIT ?)`
		args = append(args, s.namespace)
	}
	r, err := s.db.ExecContext(ctx, s.query(q), append(args, limit)...)
	if err != nil {
		return 0, sessionDBError(ctx)
	}
	n, err := r.RowsAffected()
	if err != nil {
		return 0, sessionDBError(ctx)
	}
	return n, nil
}
