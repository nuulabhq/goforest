package orm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// ErrMigrationDrift indicates that recorded migrations differ from the
// supplied history. Strict migrators check the rollback statements as well.
var ErrMigrationDrift = errors.New("orm: migration checksum drift detected")

// Migration defines a reversible versioned schema migration.
type Migration struct {
	Version string // sortable version ID, e.g. "20261223_001"
	Name    string
	Up      []string
	Down    []string
}

// Checksum returns a deterministic SHA-256 hash of the migration's Up statements.
func (m Migration) Checksum() string {
	h := sha256.New()
	for _, s := range m.Up {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// AppliedMigration records a migration stored in the migrations history table.
type AppliedMigration struct {
	Version   string
	Name      string
	Checksum  string
	AppliedAt time.Time
}

// MigrationStatus summarizes a migration's state (applied, pending, or drifted).
type MigrationStatus struct {
	Version string `json:"version"`
	Name    string `json:"name"`
	State   string `json:"state"` // "applied" | "pending" | "drifted"
}

// Migrator manages safe, reversible, checksum-verified database migrations
// (addressing Drizzle's rollback gaps and Prisma's destructive dev-reset friction).
type Migrator struct {
	engine     *Engine
	table      string
	migrations []Migration
	strict     bool
}

// NewMigrator creates a Migrator backed by engine.
func NewMigrator(engine *Engine, migrations ...Migration) *Migrator {
	sorted := append([]Migration(nil), migrations...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Version < sorted[j].Version })
	return &Migrator{
		engine:     engine,
		table:      "forest_orm_migrations",
		migrations: sorted,
	}
}

var historyTableName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// NewStrictMigrator reserves a separate history table and verifies both Up
// and Down statements. Applied versions must be an exact prefix of the
// supplied history. Use a new table, since NewMigrator records Up alone.
func NewStrictMigrator(engine *Engine, table string, migrations ...Migration) (*Migrator, error) {
	if engine == nil || !historyTableName.MatchString(table) || table == "forest_orm_migrations" {
		return nil, errors.New("orm: strict migrations require an engine and a distinct lowercase history table")
	}
	m := NewMigrator(engine, migrations...)
	m.table, m.strict = table, true
	for i, step := range m.migrations {
		if step.Version == "" || len(step.Version) > 64 || (i > 0 && step.Version == m.migrations[i-1].Version) || len(step.Up) == 0 || len(step.Down) == 0 {
			return nil, fmt.Errorf("orm: invalid, duplicate or irreversible migration %q", step.Version)
		}
		for _, statements := range [][]string{step.Up, step.Down} {
			for _, stmt := range statements {
				if strings.TrimSpace(stmt) == "" || strings.ContainsRune(stmt, 0) {
					return nil, fmt.Errorf("orm: invalid statement in migration %q", step.Version)
				}
			}
		}
		// The caller may reuse its slices after construction. Keep the
		// validated SQL stable for the entire lifetime of the runner.
		m.migrations[i].Up = slices.Clone(step.Up)
		m.migrations[i].Down = slices.Clone(step.Down)
	}
	return m, nil
}

func (m *Migrator) checksum(mig Migration) string {
	if !m.strict {
		return mig.Checksum()
	}
	h := sha256.New()
	h.Write([]byte(mig.Checksum()))
	for _, stmt := range mig.Down {
		h.Write([]byte(stmt))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (m *Migrator) drifted(rec AppliedMigration, mig Migration) bool {
	return (m.strict || rec.Checksum != "") && rec.Checksum != m.checksum(mig)
}

// Verify the whole prefix before any write, while holding the migration lock.
// A stale executable must not roll back or append to a newer database.
func (m *Migrator) verifyPrefix(applied map[string]AppliedMigration, checkSQL bool) error {
	if !m.strict {
		return nil
	}
	if len(applied) > len(m.migrations) {
		return fmt.Errorf("%w: database contains unknown versions", ErrMigrationDrift)
	}
	for _, step := range m.migrations[:len(applied)] {
		rec, ok := applied[step.Version]
		if !ok || (checkSQL && m.drifted(rec, step)) {
			return fmt.Errorf("%w: missing or changed migration %s", ErrMigrationDrift, step.Version)
		}
	}
	return nil
}

func (m *Migrator) ensureHistoryTable(ctx context.Context) error {
	d := m.engine.dialect
	sqlStr := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
  %s VARCHAR(64) PRIMARY KEY,
  %s TEXT NOT NULL,
  %s VARCHAR(64) NOT NULL,
  %s %s NOT NULL
)`,
		d.QuoteIdent(m.table),
		d.QuoteIdent("version"),
		d.QuoteIdent("name"),
		d.QuoteIdent("checksum"),
		d.QuoteIdent("applied_at"),
		d.ColumnType(&ColumnSchema{GoType: typeOfTime}),
	)
	_, err := m.engine.execSQL(ctx, m.table, "migrate_init", sqlStr)
	return err
}

var typeOfTime = reflect.TypeOf(time.Time{})

func (m *Migrator) loadApplied(ctx context.Context) (map[string]AppliedMigration, []AppliedMigration, error) {
	d := m.engine.dialect
	q := fmt.Sprintf("SELECT %s, %s, %s, %s FROM %s ORDER BY %s ASC",
		d.QuoteIdent("version"), d.QuoteIdent("name"), d.QuoteIdent("checksum"), d.QuoteIdent("applied_at"),
		d.QuoteIdent(m.table), d.QuoteIdent("version"),
	)
	rows, err := m.engine.querySQL(ctx, m.table, "migrate_status", q)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	byVer := make(map[string]AppliedMigration)
	var ordered []AppliedMigration
	for rows.Next() {
		var a AppliedMigration
		if err := rows.Scan(&a.Version, &a.Name, &a.Checksum, &a.AppliedAt); err != nil {
			return nil, nil, err
		}
		byVer[a.Version] = a
		ordered = append(ordered, a)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Version < ordered[j].Version })
	return byVer, ordered, rows.Err()
}

// preview checks for history without DDL, even on a brand new database.
// The metadata query and the subsequent history read always hit the primary.
func (m *Migrator) preview(ctx context.Context) (map[string]AppliedMigration, error) {
	var existsQuery string
	switch m.engine.dialect.Name() {
	case "postgres":
		existsQuery = "SELECT CASE WHEN to_regclass($1) IS NULL THEN 0 ELSE 1 END"
	case "sqlite":
		existsQuery = "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?"
	case "mysql":
		existsQuery = "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = ?"
	}
	if existsQuery != "" {
		var exists int
		if err := m.engine.queryRowSQL(ctx, m.table, "migrate_exists", existsQuery, m.table).Scan(&exists); err != nil {
			return nil, fmt.Errorf("orm: inspect migration history: %w", err)
		}
		if exists == 0 {
			return nil, nil
		}
	}
	applied, _, err := m.loadApplied(ctx)
	if err != nil {
		return nil, err
	}
	return applied, m.verifyPrefix(applied, false)
}

// Status reports each migration's state (applied, pending, or drifted) without mutating the DB.
func (m *Migrator) Status(ctx context.Context) ([]MigrationStatus, error) {
	applied, err := m.preview(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]MigrationStatus, 0, len(m.migrations))
	for _, mig := range m.migrations {
		state := "pending"
		if rec, ok := applied[mig.Version]; ok {
			if m.drifted(rec, mig) {
				state = "drifted"
			} else {
				state = "applied"
			}
		}
		out = append(out, MigrationStatus{Version: mig.Version, Name: mig.Name, State: state})
	}
	return out, nil
}

// DryRun verifies checksums and returns the exact pending Up SQL statements without running them.
func (m *Migrator) DryRun(ctx context.Context) ([]string, error) {
	applied, err := m.preview(ctx)
	if err != nil {
		return nil, err
	}
	var pending []string
	for _, mig := range m.migrations {
		if rec, ok := applied[mig.Version]; ok {
			if m.drifted(rec, mig) {
				return nil, fmt.Errorf("%w: migration %s (%s) modified after apply", ErrMigrationDrift, mig.Version, mig.Name)
			}
			continue
		}
		pending = append(pending, mig.Up...)
	}
	return pending, nil
}

// Up checks drift and serializes pending changes with other Up and Rollback
// calls. Native PostgreSQL and SQLite adapters commit the batch atomically.
// MySQL DDL may implicitly commit before history is recorded.
func (m *Migrator) Up(ctx context.Context) ([]string, error) {
	return m.write(ctx, (*Migrator).up)
}

func (m *Migrator) up(ctx context.Context) ([]string, error) {
	applied, _, err := m.loadApplied(ctx)
	if err != nil {
		return nil, err
	}
	if err := m.verifyPrefix(applied, true); err != nil {
		return nil, err
	}
	d := m.engine.dialect
	var ran []string

	for _, mig := range m.migrations {
		if rec, ok := applied[mig.Version]; ok {
			if m.drifted(rec, mig) {
				return ran, fmt.Errorf("%w: migration %s (%s) modified after apply", ErrMigrationDrift, mig.Version, mig.Name)
			}
			continue
		}
		err := m.engine.Transaction(ctx, func(txCtx context.Context) error {
			for _, stmt := range mig.Up {
				if _, err := m.engine.execSQL(txCtx, m.table, "migrate_up", stmt); err != nil {
					return fmt.Errorf("orm: migration %s (%s) up failed: %w", mig.Version, mig.Name, err)
				}
			}
			ins := fmt.Sprintf("INSERT INTO %s (%s, %s, %s, %s) VALUES (%s, %s, %s, %s)",
				d.QuoteIdent(m.table),
				d.QuoteIdent("version"), d.QuoteIdent("name"), d.QuoteIdent("checksum"), d.QuoteIdent("applied_at"),
				d.Placeholder(1), d.Placeholder(2), d.Placeholder(3), d.Placeholder(4),
			)
			_, err := m.engine.execSQL(txCtx, m.table, "migrate_record", ins, mig.Version, mig.Name, m.checksum(mig), time.Now().UTC())
			return err
		})
		if err != nil {
			return ran, err
		}
		ran = append(ran, mig.Version)
	}
	return ran, nil
}

// Rollback safely reverts the last `steps` applied migrations in reverse order
// inside transactions using their Down statements.
func (m *Migrator) Rollback(ctx context.Context, steps int) ([]string, error) {
	return m.write(ctx, func(locked *Migrator, ctx context.Context) ([]string, error) {
		return locked.rollback(ctx, steps)
	})
}

func (m *Migrator) rollback(ctx context.Context, steps int) ([]string, error) {
	if steps <= 0 {
		steps = 1
	}
	applied, ordered, err := m.loadApplied(ctx)
	if err != nil {
		return nil, err
	}
	if err := m.verifyPrefix(applied, true); err != nil {
		return nil, err
	}
	byVer := make(map[string]Migration, len(m.migrations))
	for _, mig := range m.migrations {
		byVer[mig.Version] = mig
	}

	d := m.engine.dialect
	var rolled []string
	for i := len(ordered) - 1; i >= 0 && len(rolled) < steps; i-- {
		ver := ordered[i].Version
		mig, ok := byVer[ver]
		if !ok {
			return rolled, fmt.Errorf("orm: cannot rollback unknown migration %q", ver)
		}
		if len(mig.Down) == 0 {
			return rolled, fmt.Errorf("orm: migration %s (%s) has no Down statements", mig.Version, mig.Name)
		}
		err := m.engine.Transaction(ctx, func(txCtx context.Context) error {
			for _, stmt := range mig.Down {
				if _, err := m.engine.execSQL(txCtx, m.table, "migrate_down", stmt); err != nil {
					return fmt.Errorf("orm: migration %s (%s) rollback failed: %w", mig.Version, mig.Name, err)
				}
			}
			del := fmt.Sprintf("DELETE FROM %s WHERE %s = %s",
				d.QuoteIdent(m.table), d.QuoteIdent("version"), d.Placeholder(1),
			)
			_, err := m.engine.execSQL(txCtx, m.table, "migrate_unrecord", del, mig.Version)
			return err
		})
		if err != nil {
			return rolled, err
		}
		rolled = append(rolled, ver)
	}
	return rolled, nil
}
