package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	c := newRootCmd()
	c.SetArgs(args)
	c.SetIn(strings.NewReader(""))
	var log bytes.Buffer
	c.SetOut(&log)
	c.SetErr(&log)
	err := c.Execute()
	return log.String(), err
}

func TestStarterFlagValidation(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	for _, args := range []string{"--orm sql", "--database fake", "--database sqlite --orm fake", "--frontend unknown", "--auth bad", "--port 0", "--port 65536", "--starter unknown", "--starter mcp --docker", "--starter mcp --database postgres"} {
		if err := runStarter(t, "", append([]string{"project"}, strings.Fields(args)...)...); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
		t.Fatal("invalid settings wrote files", entries, err)
	}
}

func TestStarterFullWizard(t *testing.T) {
	t.Chdir(t.TempDir())
	// Invalid answers prompt again. Flagged fields are skipped.
	if err := runStarter(t, "camp\n\n9090\nbad-driver\nsqlite\nsql\njwt\nvue\ny\ny\n", "--starter", "api"); err != nil {
		t.Fatal(err)
	}
	checkStarterFile(t, "camp/main.go", "mountDatabase(app, db)")
	checkStarterFile(t, "camp/database.go", "*sql.DB")
	checkStarterFile(t, "camp/web/package.json", "vue")
	checkStarterFile(t, "camp/compose.yaml", "/data/forest.db")
	checkStarterFile(t, "camp/Dockerfile", "EXPOSE 9090")
	checkStarterFile(t, "camp/.dockerignore", ".env")
	checkStarterFile(t, "camp/.gitignore", ".env")
	if info, err := os.Stat("camp/.env"); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		t.Fatal("private .env required")
	}
	if err := runStarter(t, "", "other", "--auth", "jwt"); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile("camp/.env")
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile("other/.env")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, second) || !bytes.Contains(first, []byte("JWT_SECRET=")) {
		t.Fatal("expected fresh credentials")
	}
	if err := runStarter(t, "", "camp", "--auth", "jwt"); err == nil {
		t.Fatal("overwrote project")
	}
	after, err := os.ReadFile("camp/.env")
	if err != nil || !bytes.Equal(first, after) {
		t.Fatal("changed original secrets")
	}
}

func TestModuleRegistration(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := runStarter(t, "", "camp", "--module", "example.org/team/camp"); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(dir, "camp"))
	for _, args := range []string{"module permits", "module maps --dir internal/features", "module pending --no-register", "controller orders", "command report", "command test"} {
		if output, err := testCLI(t, append([]string{"g"}, strings.Fields(args)...)...); err != nil {
			t.Fatal(output, err)
		}
	}
	checkStarterFile(t, "modules/orders/orders_service.go", "type OrdersService")
	checkStarterFile(t, "main.go", `"example.org/team/camp/modules/permits"`)
	checkStarterFile(t, "main.go", `"example.org/team/camp/internal/features/maps"`)
	checkStarterFile(t, "main.go", "maps.Module(),")
	checkStarterFile(t, "command_test_cmd.go", `registerCommand("test"`)
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(src, []byte("pending")) {
		t.Fatal("ignored --no-register")
	}
	if err := registerModule("modules", "permits"); err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{"module permits", "module greeting", "command report", "command greet", "module type"} {
		if _, err := testCLI(t, append([]string{"g"}, strings.Fields(args)...)...); err == nil {
			t.Errorf("accepted %s", args)
		}
	}
	unchanged, err := os.ReadFile("main.go")
	if err != nil || !bytes.Equal(src, unchanged) {
		t.Fatal("changed registration on repeated generation")
	}
}

func TestStarterEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("compiles generated projects")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ auth, web string }{{"jwt", "vue"}, {"api-key", "html"}} {
		t.Run(tc.auth, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			t.Setenv("GOWORK", "off")
			t.Setenv("FOREST_REDIS_ADDR", "")
			if err := runStarter(t, "", "ranger", "--frontend", tc.web, "--database", "sqlite", "--auth", tc.auth, "--docker"); err != nil {
				t.Fatal(err)
			}
			t.Chdir(filepath.Join(dir, "ranger"))
			t.Setenv("DATABASE_URL", filepath.Join(dir, "test.db"))
			cli := func(args ...string) string {
				t.Helper()
				out, err := testCLI(t, args...)
				if err != nil {
					t.Fatalf("forest %v: %v\n%s", args, err, out)
				}
				return out
			}
			cli("g", "command", "report")
			cli("g", "module", "permits")
			for _, args := range [][]string{{"mod", "edit", "-replace=github.com/nuulabhq/goforest=" + root}, {"test", "-mod=mod", "-count=1", "./..."}} {
				cmd := exec.Command("go", args...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("go %v: %v\n%s", args, err, out)
				}
			}
			if tc.auth == "jwt" {
				for _, pair := range [][2]string{{"commands report --name Cedar", "report: Cedar"}, {"migrate", "Applied 1"}, {"seed", "Seeded"}, {"rollback 1", "Rolled back 1"}, {"queue work --once", "Hello, Timber!"}, {"schedule run --once --command report -- --name Birch", "report: Birch"}} {
					if out := cli(strings.Fields(pair[0])...); !strings.Contains(out, pair[1]) {
						t.Fatalf("%s returned %s", pair[0], out)
					}
				}
			}
		})
	}
}
