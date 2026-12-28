package main

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/plugin/registry"
	"github.com/nuulabhq/goforest/plugin/scaffold"
	"github.com/nuulabhq/goforest/version"
)

func TestPluginExecChecksSnapshotBeforeBuilding(t *testing.T) {
	files, err := scaffold.Files(scaffold.Options{ID: "acme/check"})
	if err != nil {
		t.Fatal(err)
	}
	// A bad checkout must never be opened before verifying the bundle and
	// checking every source file, including tests.
	invalidSDK := t.TempDir()
	b, err := registry.Pack(files)
	if err != nil {
		t.Fatal(err)
	}
	b.Files["plugin.go"] += "\n"
	if err := testPlugin(t.Context(), b, invalidSDK); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("expected snapshot mismatch, got %v", err)
	}
	files["extra_test.go"] = "package plugin\nimport \"unsafe\"\nvar _ unsafe.Pointer\n"
	b, err = registry.Pack(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := testPlugin(t.Context(), b, invalidSDK); err == nil || !strings.Contains(err.Error(), "go.native") {
		t.Fatalf("expected blocked test source, got %v", err)
	}
	delete(files, "extra_test.go")
	delete(files, "go.mod")
	b, err = registry.Pack(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := testPlugin(t.Context(), b, invalidSDK); err == nil || !strings.Contains(err.Error(), "standalone plugin") {
		t.Fatalf("expected missing module, got %v", err)
	}
}

func TestPluginExecUsesOnlySnapshotAndSelectedCheckout(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a real plugin test binary")
	}
	sdk, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	files, err := scaffold.Files(scaffold.Options{ID: "acme/check"})
	if err != nil {
		t.Fatal(err)
	}
	// Deliberately select a version which cannot exist in the module cache.
	dep := frameworkPath + " v" + version.Dependency()
	if !strings.Contains(files["go.mod"], dep) {
		t.Fatalf("missing %q in scaffold go.mod", dep)
	}
	files["go.mod"] = strings.Replace(files["go.mod"], dep, dep+"-offline-check", 1)
	files["go.mod"] += "\nreplace " + frameworkPath + " => ../unused-author-checkout\n"
	files["isolation_test.go"] = `package plugin
import ("os"; "testing")
func TestSnapshot(t *testing.T) {
	for _, key := range []string{"FOREST_PLUGIN_SENTINEL", "GOFLAGS", "GOPROXY", "PATH", "GOWORK"} {
		if _, ok := os.LookupEnv(key); ok { t.Errorf("inherited %s", key) }
	}
	if _, err := os.Stat("plugin.go"); err != nil { t.Fatal(err) }
	if _, err := os.Stat("local-only"); !os.IsNotExist(err) { t.Fatal("unexpected local inputs") }
	if os.Getenv("HOME") != os.TempDir() { t.Fatal("expected a private home") }
}`
	t.Chdir(t.TempDir())
	if err := writeNewFiles(".", files); err != nil {
		t.Fatal(err)
	}
	if err := writeNewFiles(".", map[string]string{
		"local-only":       "excluded from the bundle",
		"go.work":          "invalid workspace",
		"extra/ignored.go": "not part of this package",
	}); err != nil {
		t.Fatal(err)
	}
	b, err := registry.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := maps.Clone(b.Files)
	// Subsequent author edits, workspace files and environment overrides must
	// have no effect on the already reviewed snapshot.
	if err := os.WriteFile("plugin.go", []byte("changed after review"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FOREST_PLUGIN_SENTINEL", "private")
	t.Setenv("GOFLAGS", "-invalid-flag")
	t.Setenv("GOWORK", "invalid")
	t.Setenv("GOPROXY", "invalid")
	tmp := t.TempDir()
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, tmp)
	}
	if err := testPlugin(t.Context(), b, sdk); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(snapshot, b.Files) {
		t.Fatal("test mutated reviewed bundle")
	}
	checkStarterFile(t, "plugin.go", "changed after review")
	checkStarterFile(t, "go.mod", "unused-author-checkout")
	if entries, err := filepath.Glob(filepath.Join(tmp, "forest-plugin-test-*")); err != nil || len(entries) != 0 {
		t.Fatalf("snapshot cleanup: %v %v", entries, err)
	}
}

func TestPluginExecReportsFailedTest(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a real plugin test binary")
	}
	files, err := scaffold.Files(scaffold.Options{ID: "acme/check"})
	if err != nil {
		t.Fatal(err)
	}
	files["go.mod"] = "module example.org/check\ngo 1.26.0\n"
	files["plugin.go"] = "package plugin\n"
	files["plugin_test.go"] = `package plugin
import "testing"
func TestFailure(t *testing.T) { t.Fatal("expected test failure") }`
	b, err := registry.Pack(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := testPlugin(t.Context(), b, ""); err == nil || !strings.Contains(err.Error(), "expected test failure") {
		t.Fatalf("missing failure diagnostics: %v", err)
	}
	delete(files, "plugin_test.go")
	b, err = registry.Pack(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := testPlugin(t.Context(), b, ""); err == nil || !strings.Contains(err.Error(), "no Go tests") {
		t.Fatalf("expected missing test files to prevent a passing test record, got %v", err)
	}
}
