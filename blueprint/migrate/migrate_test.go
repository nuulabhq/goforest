package migrate

import (
	"bytes"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/blueprint/dbconn"
	"github.com/nuulabhq/goforest/orm"
)

func history() []Step {
	return []Step{
		{Version: "000001", Up: []string{"CREATE TABLE teams (id INTEGER PRIMARY KEY)"}, Down: []string{"DROP TABLE teams"}},
		{Version: "000002", Up: []string{"ALTER TABLE teams ADD COLUMN code VARCHAR(30)"}, Down: []string{"ALTER TABLE teams DROP COLUMN code"}},
	}
}

func TestGeneratedCommand(t *testing.T) {
	name := filepath.Join(t.TempDir(), "app.sqlite")
	steps := history()
	cmd := func(want string, args ...string) {
		t.Helper()
		var out bytes.Buffer
		err := Run(t.Context(), "sqlite", steps, name, args, &out)
		if err != nil || !strings.Contains(out.String(), want) {
			t.Fatalf("%s: got %q, %v", args, out.String(), err)
		}
	}
	for _, args := range [][]string{{"up"}, {"rollback"}, {"rollback", "--confirm", "--force"}, {"status", "--confirm"}, {"unknown"}} {
		if err := Run(t.Context(), "sqlite", steps, name, args, &bytes.Buffer{}); err == nil {
			t.Errorf("%s accepted", args)
		}
	}
	cmd("000001  pending", "status")
	cmd("CREATE TABLE teams", "dry-run")
	if _, err := os.Stat(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("read command created a database")
	}
	cmd("up: 000001, 000002", "up", "--confirm")
	cmd("No changes.", "up", "--confirm")
	cmd("000002  applied", "status")
	cmd("No pending migrations.", "dry-run")
	cmd("rollback: 000002", "rollback", "--confirm")
	cmd("000001  applied\n000002  pending", "status")
	cmd("ALTER TABLE teams", "dry-run")
	cmd("rollback: 000001", "rollback", "--confirm")
	cmd("No changes.", "rollback", "--confirm")
}

func TestStrictHistory(t *testing.T) {
	db, err := dbconn.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	runner, err := New(db, "sqlite", history())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runner.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func([]Step) []Step{
		func(s []Step) []Step { s[0].Down[0] = "DROP TABLE something_else"; return s },
		func(s []Step) []Step { s[1].Up[0] = "ALTER TABLE teams ADD COLUMN other INT"; return s },
		func(s []Step) []Step { return s[:1] },
		func(s []Step) []Step { s[0].Version = "000000"; return s },
	} {
		changed, err := New(db, "sqlite", edit(history()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = changed.DryRun(t.Context()); !errors.Is(err, orm.ErrMigrationDrift) {
			t.Error("dry run ignored drift", err)
		}
		if _, err = changed.Up(t.Context()); !errors.Is(err, orm.ErrMigrationDrift) {
			t.Error("up ignored drift", err)
		}
		if _, err = changed.Rollback(t.Context(), 1); !errors.Is(err, orm.ErrMigrationDrift) {
			t.Error("rollback ignored drift", err)
		}
	}
	if _, err = db.Exec("UPDATE forest_blueprint_migrations SET checksum='' WHERE version='000001'"); err != nil {
		t.Fatal(err)
	}
	status, err := runner.Status(t.Context())
	if err != nil || len(status) != 2 || status[0].State != "drifted" || status[1].State != "applied" {
		t.Fatalf("status after drift: %+v %v", status, err)
	}
	if _, err = runner.Rollback(t.Context(), 1); !errors.Is(err, orm.ErrMigrationDrift) {
		t.Fatal("rollback accepted erased checksum", err)
	}
}

func TestMigrationLockAndRollback(t *testing.T) {
	file := filepath.Join(t.TempDir(), "lock.sqlite")
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if err := Run(t.Context(), "sqlite", history(), file, []string{"up", "--confirm"}, &bytes.Buffer{}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	db, err := dbconn.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err = db.QueryRow("SELECT COUNT(*) FROM forest_blueprint_migrations").Scan(&n); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	failed := append(history(), Step{Version: "000003", Up: []string{"CREATE TABLE stale(id INTEGER)", "CREATE TABLE teams (id INTEGER)"}, Down: []string{"DROP TABLE stale"}})
	runner, err := New(db, "sqlite", failed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runner.Up(t.Context()); err == nil {
		t.Fatal("expected DDL error")
	}
	if err = db.QueryRow("SELECT COUNT(*) FROM sqlite_schema WHERE name='stale'").Scan(&n); err != nil || n != 0 {
		t.Fatal("transaction left partial schema", n, err)
	}
}

func TestRender(t *testing.T) {
	valid := history()
	valid[0].Up[0] = "CREATE TABLE `users` (name VARCHAR(30) DEFAULT 'quoted \"value\"')"
	src, err := Render("mysql", valid)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "main.go", src, parser.AllErrors); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(src, []byte("DATABASE_URL")) || !bytes.Contains(src, []byte("`users`")) {
		t.Fatalf("unexpected source: %s", src)
	}
	for _, steps := range [][]Step{
		{{Version: "000001", Up: []string{"CREATE TABLE x(id INT)"}}},
		{{Version: "000001", Up: []string{"SELECT 1; SELECT 2"}, Down: []string{"SELECT 3"}}},
		{valid[0], valid[0]}, {valid[1], valid[0]},
	} {
		if _, err := Render("sqlite", steps); err == nil {
			t.Errorf("invalid history accepted: %+v", steps)
		}
	}
}

func TestServerMigrations(t *testing.T) {
	for _, driver := range []string{"postgres", "mysql"} {
		t.Run(driver, func(t *testing.T) {
			key := "FOREST_TEST_" + strings.ToUpper(driver) + "_URL"
			dsn := os.Getenv(key)
			if dsn == "" {
				t.Skipf("set %s to a disposable database", key)
			}
			db, err := dbconn.Open(driver, dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			name := fmt.Sprintf("forest_migration_%d", time.Now().UnixNano())
			if _, err = db.Exec("CREATE SCHEMA " + name); err != nil {
				t.Fatal(err)
			}
			drop, selectSchema := "DROP SCHEMA "+name, "USE "+name
			if driver == "postgres" {
				drop += " CASCADE"
				selectSchema = "SET search_path TO " + name
			}
			defer func() {
				if _, err := db.Exec(drop); err != nil {
					t.Error(err)
				}
			}()
			if _, err = db.Exec(selectSchema); err != nil {
				t.Fatal(err)
			}
			runner, err := New(db, driver, history())
			if err != nil {
				t.Fatal(err)
			}
			if sql, err := runner.DryRun(t.Context()); err != nil || len(sql) != 2 {
				t.Fatal(sql, err)
			}
			if ran, err := runner.Up(t.Context()); err != nil || len(ran) != 2 {
				t.Fatal(ran, err)
			}
			if ran, err := runner.Up(t.Context()); err != nil || len(ran) != 0 {
				t.Fatal(ran, err)
			}
			if ran, err := runner.Rollback(t.Context(), 1); err != nil || len(ran) != 1 || ran[0] != "000002" {
				t.Fatal(ran, err)
			}
			if status, err := runner.Status(t.Context()); err != nil || status[1].State != "pending" {
				t.Fatal(status, err)
			}
		})
	}
}
