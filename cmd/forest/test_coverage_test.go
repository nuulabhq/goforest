package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestForestTestCoverage(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GOWORK", "off")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TEMP", tmp)
	if err := os.Mkdir("catalog", 0755); err != nil {
		t.Fatal(err)
	}
	for path, src := range map[string]string{
		"go.mod": "module example.org/shop\n\ngo 1.26.0\n",
		"catalog/catalog.go": `package catalog
func Price() int { return 10 }
func Stock() int { return 20 }
`,
		"catalog/catalog_test.go": `package catalog
import "testing"
func TestStock(t *testing.T) { Stock() }
`,
		"shop_test.go": `package shop
import ("testing"; "example.org/shop/catalog")
func TestE2EPrice(t *testing.T) { catalog.Price() }
`,
	} {
		if err := os.WriteFile(path, []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
	}

	run := func(args ...string) string {
		t.Helper()
		cmd := newTestCmd()
		var buf bytes.Buffer
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, &buf)
		}
		return buf.String()
	}
	if out := run("--race=false"); strings.Contains(out, "coverage:") || strings.Contains(out, "total:") {
		t.Fatalf("unexpected coverage without --cover: %s", out)
	}
	if out := run("--race=false", "--cover", "--e2e", "."); !strings.Contains(out, "total: (statements) 50.0%") {
		t.Fatalf("expected coverage of an imported package from E2E tests: %s", out)
	}
	if out := run("--race=false", "--cover"); !strings.Contains(out, "total: (statements) 100.0%") {
		t.Fatalf("expected coverage across both test packages: %s", out)
	}
	if files, err := filepath.Glob(filepath.Join(tmp, "forest-cover-*")); err != nil || len(files) != 0 {
		t.Fatalf("temporary profiles left behind: %v %v", files, err)
	}
	if _, err := os.Stat("coverage.out"); !os.IsNotExist(err) {
		t.Fatalf("unexpected project coverage profile: %v", err)
	}
}
