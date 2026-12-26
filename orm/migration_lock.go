package orm

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"
)

type migrationWrite func(*Migrator, context.Context) ([]string, error)

// The lock covers table creation, reading history, running SQL and recording
// checksums. Taking it after the initial SELECT lets two processes see the
// same pending versions on an empty database.
func (m *Migrator) write(ctx context.Context, apply migrationWrite) ([]string, error) {
	ctx, _, err := m.engine.transactionContext(ctx)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(m.migrations))
	for _, mig := range m.migrations {
		if seen[mig.Version] {
			return nil, fmt.Errorf("orm: duplicate migration version %q", mig.Version)
		}
		seen[mig.Version] = true
	}
	run := func(locked *Migrator, ctx context.Context) ([]string, error) {
		if err := locked.ensureHistoryTable(ctx); err != nil {
			return nil, err
		}
		return apply(locked, ctx)
	}

	switch m.engine.exec.(type) {
	case *sqlDBExecutor, *pgxDBExecutor:
		switch m.engine.dialect.Name() {
		case "postgres":
			var versions []string
			err := m.engine.Transaction(ctx, func(tx context.Context) error {
				if _, err := m.engine.execSQL(tx, m.table, "migrate_lock", "SELECT pg_advisory_xact_lock(hashtext('forest_orm_migrations'))"); err != nil {
					return fmt.Errorf("orm: acquire PostgreSQL migration lock: %w", err)
				}
				var err error
				versions, err = run(m, tx)
				return err
			})
			if err != nil {
				return nil, err
			}
			return versions, nil
		case "sqlite", "mysql":
			if transactionFrom(ctx) != nil {
				return nil, errors.New("orm: run SQLite and MySQL migrations outside an application transaction")
			}
			pool := m.engine.exec.(*sqlDBExecutor).db.(*sql.DB)
			conn, err := pool.Conn(ctx)
			if err != nil {
				return nil, err
			}
			defer conn.Close()
			if m.engine.dialect.Name() == "sqlite" {
				return m.writeSQLite(ctx, conn, run)
			}
			return m.writeMySQL(ctx, conn, run)
		}
	}

	// Custom drivers have no portable cross-process lock. Protect concurrent
	// calls on the same Engine and let a waiting caller cancel.
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case m.engine.migrationGate <- struct{}{}:
		defer func() { <-m.engine.migrationGate }()
	}
	return run(m, ctx)
}

// BEGIN IMMEDIATE obtains SQLite's writer reservation before reading history.
// sql.DB.BeginTx would open a deferred transaction with most SQLite drivers.
type sqliteMigrationTx struct{ *sqlDBExecutor }

func (tx *sqliteMigrationTx) Commit(ctx context.Context) error {
	_, err := tx.Exec(ctx, "COMMIT")
	return err
}

func (tx *sqliteMigrationTx) Rollback(ctx context.Context) error {
	_, err := tx.Exec(ctx, "ROLLBACK")
	return err
}

func (m *Migrator) writeSQLite(ctx context.Context, conn *sql.Conn, run migrationWrite) ([]string, error) {
	tx := &sqliteMigrationTx{&sqlDBExecutor{db: conn}}
	if _, err := tx.Exec(ctx, "BEGIN IMMEDIATE"); err != nil {
		return nil, fmt.Errorf("orm: acquire SQLite migration lock: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if tx.Rollback(cleanup) != nil {
				discardMigrationConn(conn)
			}
		}
	}()
	versions, err := run(m, context.WithValue(ctx, ormTxKey{}, &transaction{owner: m.engine, tx: tx}))
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	committed = true
	return versions, nil
}

// A session-scoped MySQL lock survives implicit DDL commits. All work runs
// on the leased connection, including when the pool has only one slot.
func (m *Migrator) writeMySQL(ctx context.Context, conn *sql.Conn, run migrationWrite) (versions []string, err error) {
	const lock = "CONCAT('forest.', MD5(DATABASE()))"
	var held int
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK("+lock+", 30)").Scan(&held); err != nil {
		discardMigrationConn(conn)
		return nil, fmt.Errorf("orm: acquire MySQL migration lock: %w", err)
	}
	if held != 1 {
		return nil, errors.New("orm: timed out waiting for MySQL migration lock")
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var released int
		if releaseErr := conn.QueryRowContext(cleanup, "SELECT RELEASE_LOCK("+lock+")").Scan(&released); releaseErr != nil || released != 1 {
			discardMigrationConn(conn)
			err = errors.Join(err, errors.New("orm: failed to release MySQL migration lock, discarded connection"), releaseErr)
		}
	}()
	pinned := *m
	e := m.engine
	pinned.engine = New(&sqlDBExecutor{db: conn}, e.dialect,
		WithLogger(e.logger), WithSlowQueryThreshold(e.slowQueryThreshold), WithQueryLogging(e.logQueries))
	pinned.engine.Use(e.middleware...)
	return run(&pinned, ctx)
}

// Never return a connection with an uncertain session lock to the pool.
func discardMigrationConn(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}
