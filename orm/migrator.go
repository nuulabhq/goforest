package orm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"time"
)

// ErrMigrationDrift is returned when an already-applied migration's Up SQL has
// been altered since it was recorded (non-destructive drift detection).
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
	if err := m.ensureHistoryTable(ctx); err != nil {
		return nil, nil, err
	}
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

// Status reports each migration's state (applied, pending, or drifted) without mutating the DB.
func (m *Migrator) Status(ctx context.Context) ([]MigrationStatus, error) {
	applied, _, err := m.loadApplied(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]MigrationStatus, 0, len(m.migrations))
	for _, mig := range m.migrations {
		state := "pending"
		if rec, ok := applied[mig.Version]; ok {
			if rec.Checksum != "" && rec.Checksum != mig.Checksum() {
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
	applied, _, err := m.loadApplied(ctx)
	if err != nil {
		return nil, err
	}
	var pending []string
	for _, mig := range m.migrations {
		if rec, ok := applied[mig.Version]; ok {
			if rec.Checksum != "" && rec.Checksum != mig.Checksum() {
				return nil, fmt.Errorf("%w: migration %s (%s) modified after apply", ErrMigrationDrift, mig.Version, mig.Name)
			}
			continue
		}
		pending = append(pending, mig.Up...)
	}
	return pending, nil
}

// Up verifies historical checksums for drift and applies all pending migrations
// transactionally (each migration runs in its own transaction / savepoint).
func (m *Migrator) Up(ctx context.Context) ([]string, error) {
	applied, _, err := m.loadApplied(ctx)
	if err != nil {
		return nil, err
	}
	d := m.engine.dialect
	var ran []string

	for _, mig := range m.migrations {
		if rec, ok := applied[mig.Version]; ok {
			if rec.Checksum != "" && rec.Checksum != mig.Checksum() {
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
			_, err := m.engine.execSQL(txCtx, m.table, "migrate_record", ins, mig.Version, mig.Name, mig.Checksum(), time.Now().UTC())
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
	if steps <= 0 {
		steps = 1
	}
	_, ordered, err := m.loadApplied(ctx)
	if err != nil {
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
