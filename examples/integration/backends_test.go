// Package integration exercises Forest against live storage engines. PostgreSQL
// and MySQL need disposable instances with permission to create schemas.
package integration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/redis/go-redis/v9"
	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest/idempotency"
	"github.com/nuulabhq/goforest/orm"
)

func service(t *testing.T, name string) string {
	t.Helper()
	if value := os.Getenv(name); value != "" {
		return value
	}
	if os.Getenv("FOREST_REQUIRE_BACKENDS") == "1" {
		t.Fatalf("service tests require %s", name)
	}
	t.Skipf("set %s for live tests", name)
	return ""
}

func openDB(t *testing.T, driver, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1) // a lock must not consume an extra connection
	t.Cleanup(func() { db.Close() })
	if err := db.PingContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestSQLiteMigrationRecovery(t *testing.T) {
	dsn := "file:" + filepath.Join(t.TempDir(), "trails.db")
	open := func(mode string) *sql.DB {
		return openDB(t, "sqlite", dsn+"?mode="+mode+"&_pragma=busy_timeout(5000)")
	}
	db := open("rwc")
	engine := func(db *sql.DB) *orm.Engine { return orm.NewSQL(db, orm.SQLiteDialect{}) }
	checkMigrations(t, db, engine(db), engine(open("rw")), engine(open("ro")),
		"SELECT COUNT(*) FROM sqlite_master WHERE name = 'forest_orm_migrations'")
}

func TestPostgresMigrationRecovery(t *testing.T) {
	ctx := t.Context()
	url := service(t, "FOREST_TEST_POSTGRES_URL")
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	admin := stdlib.OpenDB(*cfg.ConnConfig)
	defer admin.Close()
	schema := fmt.Sprintf("forest_test_%d", time.Now().UnixNano())
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer admin.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE")
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db := stdlib.OpenDB(*cfg.ConnConfig)
	db.SetMaxOpenConns(1)
	defer db.Close()
	ro := cfg.ConnConfig.Copy()
	ro.RuntimeParams["default_transaction_read_only"] = "on"
	read := stdlib.OpenDB(*ro)
	defer read.Close()
	checkMigrations(t, db, orm.NewPGXPool(pool), orm.NewSQL(db, orm.PostgresDialect{}), orm.NewSQL(read, orm.PostgresDialect{}),
		"SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = 'forest_orm_migrations'")
}

func TestMySQLMigrationRecovery(t *testing.T) {
	ctx := t.Context()
	cfg, err := mysql.ParseDSN(service(t, "FOREST_TEST_MYSQL_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	admin := openDB(t, "mysql", cfg.FormatDSN())
	schema := fmt.Sprintf("forest_test_%d", time.Now().UnixNano())
	if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+schema); err != nil {
		t.Fatal(err)
	}
	defer admin.ExecContext(ctx, "DROP DATABASE "+schema)
	cfg.DBName = schema
	cfg.ParseTime = true
	db := openDB(t, "mysql", cfg.FormatDSN())
	first := orm.NewSQL(db, orm.MySQLDialect{})
	second := orm.NewSQL(openDB(t, "mysql", cfg.FormatDSN()), orm.MySQLDialect{})
	checkMigrations(t, db, first, second, first,
		"SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'forest_orm_migrations'")
}

func checkMigrations(t *testing.T, db *sql.DB, first, second, reader *orm.Engine, historyCount string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	initial := orm.Migration{Version: "001", Name: "trails", Up: []string{"CREATE TABLE trails (id INTEGER PRIMARY KEY)"}, Down: []string{"DROP TABLE trails"}}
	preview := orm.NewMigrator(reader, initial)
	status, err := preview.Status(ctx)
	if err != nil || len(status) != 1 || status[0].State != "pending" {
		t.Fatalf("empty status %v: %v", status, err)
	}
	if sql, err := preview.DryRun(ctx); err != nil || !slices.Equal(sql, initial.Up) {
		t.Fatalf("preview %v: %v", sql, err)
	}
	checkCount := func(query string, want int) {
		t.Helper()
		var count int
		if err := db.QueryRowContext(ctx, query).Scan(&count); err != nil || count != want {
			t.Fatalf("%s: count %d, want %d: %v", query, count, want, err)
		}
	}
	checkCount(historyCount, 0)

	// Independent pools must coordinate even when history doesn't exist yet.
	type result struct {
		versions []string
		err      error
	}
	done := make(chan result, 2)
	start := make(chan struct{})
	for _, engine := range []*orm.Engine{first, second} {
		go func() {
			<-start
			v, err := orm.NewMigrator(engine, initial).Up(ctx)
			done <- result{v, err}
		}()
	}
	close(start)
	a, b := <-done, <-done
	if a.err != nil || b.err != nil || !slices.Equal(append(a.versions, b.versions...), []string{"001"}) {
		t.Fatalf("concurrent apply: %v (%v), %v (%v)", a.versions, a.err, b.versions, b.err)
	}
	if sql, err := preview.DryRun(ctx); err != nil || len(sql) != 0 {
		t.Fatalf("preview after apply %v: %v", sql, err)
	}
	drift := initial
	drift.Up = []string{"CREATE TABLE trails (id INTEGER)"}
	if _, err := orm.NewMigrator(second, drift).Up(ctx); !errors.Is(err, orm.ErrMigrationDrift) {
		t.Fatalf("drift was not detected: %v", err)
	}

	// Prove rollback of data and history after a failed write, then let a
	// different connection take over. MySQL DDL can commit implicitly, so
	// this retry uses only transactional DML.
	change := orm.Migration{Version: "002", Name: "seed", Up: []string{"INSERT INTO trails VALUES (1)", "INSERT INTO trails VALUES (1)"}, Down: []string{"DELETE FROM trails WHERE id = 1"}}
	if ran, err := orm.NewMigrator(first, initial, change).Up(ctx); err == nil || len(ran) != 0 {
		t.Fatalf("expected failed migration, got %v, %v", ran, err)
	}
	checkCount("SELECT COUNT(*) FROM trails", 0)
	checkCount("SELECT COUNT(*) FROM forest_orm_migrations", 1)
	change.Up = change.Up[:1]
	retry := orm.NewMigrator(second, initial, change)
	if ran, err := retry.Up(ctx); err != nil || !slices.Equal(ran, []string{"002"}) {
		t.Fatalf("retry %v: %v", ran, err)
	}
	checkCount("SELECT COUNT(*) FROM trails", 1)
	if rolled, err := retry.Rollback(ctx, 2); err != nil || !slices.Equal(rolled, []string{"002", "001"}) {
		t.Fatalf("rollback %v: %v", rolled, err)
	}
	checkCount("SELECT COUNT(*) FROM forest_orm_migrations", 0)
}

func TestRedisIdempotencyRecovery(t *testing.T) {
	opts, err := redis.ParseURL(service(t, "FOREST_TEST_REDIS_URL"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	prefix := fmt.Sprintf("forest:test:%d:", time.Now().UnixNano())
	client := redis.NewClient(opts)
	first := idempotency.NewRedisStore(client, prefix)
	_, acquired, err := first.Acquire(ctx, "job", "content", time.Second)
	client.Close() // simulate the first worker exiting with an unfinished job
	if err != nil || !acquired {
		t.Fatalf("first lease %v: %v", acquired, err)
	}
	worker := redis.NewClient(opts)
	defer worker.Close()
	second := idempotency.NewRedisStore(worker, prefix)
	defer second.Release(ctx, "job")
	if record, ok, err := second.Acquire(ctx, "job", "content", time.Minute); err != nil || ok || record == nil || record.Status != idempotency.StatusInFlight {
		t.Fatalf("second worker must wait: %v, %v, %v", record, ok, err)
	}
	for {
		select {
		case <-ctx.Done():
			t.Fatal("abandoned lease did not expire")
		case <-time.After(25 * time.Millisecond):
		}
		if _, acquired, err := second.Acquire(ctx, "job", "content", time.Minute); err != nil {
			t.Fatal(err)
		} else if acquired {
			break
		}
	}
	if err := second.Complete(ctx, &idempotency.Record{Key: "job", Fingerprint: "content", Body: []byte("saved")}, time.Minute); err != nil {
		t.Fatal(err)
	}
	reconnect := redis.NewClient(opts)
	defer reconnect.Close()
	record, ok, err := idempotency.NewRedisStore(reconnect, prefix).Acquire(ctx, "job", "content", time.Minute)
	if err != nil || ok || record == nil || record.Status != idempotency.StatusCompleted || string(record.Body) != "saved" {
		t.Fatalf("expected replay after reconnect: %v, %v, %v", record, ok, err)
	}
}
