package main

import (
	"go/format"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStarterDatabaseTemplates(t *testing.T) {
	for _, database := range []string{"sqlite", "postgres", "mysql"} {
		for _, mode := range []string{"forest", "sql"} {
			t.Run(database+"/"+mode, func(t *testing.T) {
				files, err := dataStarterFiles(database, mode)
				if err != nil {
					t.Fatal(err)
				}
				for name, source := range files {
					if _, err := format.Source([]byte(source)); err != nil {
						t.Fatalf("%s failed to parse: %v", name, err)
					}
				}
				read := files["database.go"]
				if !strings.Contains(files["migrations.go"], "orm.NewMigrator(") {
					t.Fatal("missing migration runner")
				}
				if mode == "forest" && !strings.Contains(read, ".Paginate(") {
					t.Fatal("missing ORM pagination")
				}
				if mode == "sql" && !strings.Contains(read, "db.QueryContext(") {
					t.Fatal("missing database/sql query")
				}
				if database == "mysql" && !strings.Contains(read, "cfg.ParseTime = true") {
					t.Fatal("MySQL history timestamps must scan into time.Time")
				}
				if database == "sqlite" && !testing.Short() {
					testStarterSQLite(t, files)
				}
			})
		}
	}
	for _, pair := range [][2]string{{"no-such-db", "forest"}, {"sqlite", "no-such-mode"}} {
		if _, err := dataStarterFiles(pair[0], pair[1]); err == nil {
			t.Errorf("accepted %v", pair)
		}
	}
}

func testStarterSQLite(t *testing.T, files map[string]string) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files["go.mod"] = "module example.org/dbtest\n\ngo 1.26.0\n\nrequire (\n github.com/nuulabhq/goforest v0.0.0\n modernc.org/sqlite v1.64.0\n)\n"
	for name, contents := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"mod", "edit", "-replace=github.com/nuulabhq/goforest=" + root},
		{"test", "-mod=mod", "-count=1", "-timeout=30s", "."},
	} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
}
