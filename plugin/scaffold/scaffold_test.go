package scaffold

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/plugin/manifest"
)

func generateFixture(t *testing.T, o Options) (manifest.Manifest, map[string]string) {
	t.Helper()
	out, err := Files(o)
	if err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Parse([]byte(out[manifest.Filename]))
	if err != nil {
		t.Fatal(err)
	}
	return m, out
}

func TestStarter(t *testing.T) {
	const id = "parks/directory"
	m, out := generateFixture(t, Options{ID: id})
	for _, key := range []string{"plugin.go", "plugin_test.go", "go.mod", "README.md", "sdk/actions.ts", "sdk/actions.json"} {
		if out[key] == "" {
			t.Errorf("missing %s", key)
		}
	}
	if m.ID != id || m.Version != "v0.1.0" || !m.Has("ai") || !m.Has("mcp") || m.Has("database") {
		t.Fatal(m)
	}
	for _, features := range [][]string{{"service"}, {"job"}, {"workflow"}, {"command"}, {"webhook"}, {"sdk"}, {"graphql"}, {"database"}} {
		m, out := generateFixture(t, Options{ID: id, Features: features})
		if !m.Has("service") || !m.Has(features[0]) || (out["sdk/actions.json"] != "") != m.Has("sdk") || (out["database_gen.go"] != "") != m.Has("database") {
			t.Fatal(m)
		}
		if m.Has("sdk") != m.Has("rest") {
			t.Fatal(m)
		}
	}
	for _, o := range []Options{{ID: "../invalid"}, {ID: id, Features: []string{"shell"}}, {ID: id, Features: []string{"sdk", "sdk"}}, {ID: id, Version: "latest"}, {ID: id, Database: "invalid"}, {ID: id, ForestDir: t.TempDir()}} {
		if _, err := Files(o); err == nil {
			t.Errorf("accepted %#v", o)
		}
	}
}

func TestDatabaseHistory(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres", "mysql"} {
		t.Run(dialect, func(t *testing.T) {
			m, out := generateFixture(t, Options{ID: "parks/trail-guide", Features: manifest.Features(), Database: dialect})
			doc, err := blueprint.Decode([]byte(out["blueprint.json"]))
			if err != nil {
				t.Fatal(err)
			}
			if doc.Database != dialect || !strings.HasPrefix(doc.Models["Item"].Table, m.DatabasePrefix()) || !strings.Contains(out["migrations/001.sql"], "FOREIGN KEY") || !strings.Contains(out["sdk/forest.schema.json"], "items") {
				t.Fatal("missing database artifacts")
			}
			generated, err := SyncDatabase(m, *doc, out)
			if err != nil {
				t.Fatal(err)
			}
			for path, file := range generated {
				if out[path] != file {
					t.Fatalf("drift in %s", path)
				}
			}
			doc.Models["Item"].Fields["detail"] = blueprint.Field{Type: "text", Nullable: true}
			changed, err := SyncDatabase(m, *doc, out)
			if err != nil {
				t.Fatal(err)
			}
			if changed["migrations/001.sql"] != out["migrations/001.sql"] || !strings.Contains(changed["migrations/002.sql"], "ALTER TABLE") || strings.Contains(changed["sdk/forest.schema.json"], "detail") {
				t.Fatal("migration or policy drift")
			}
			item := doc.Models["Item"]
			item.Policy.Fields = append(item.Policy.Fields, "detail")
			doc.Models["Item"] = item
			policy, err := SyncDatabase(m, *doc, changed)
			if err != nil {
				t.Fatal(err)
			}
			if policy[historyFile] != changed[historyFile] || !strings.Contains(policy["sdk/forest.schema.json"], "detail") {
				t.Fatal("policy change should only update contract and schema")
			}
			for _, file := range []string{historyFile, "migrations/001.sql", "migrations/002.sql", "migrations/003.sql"} {
				drift := maps.Clone(policy)
				drift[file] = "changed"
				if _, err := SyncDatabase(m, *doc, drift); err == nil {
					t.Errorf("accepted modified %s", file)
				}
			}
			initial, err := blueprint.Decode([]byte(out["blueprint.json"]))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := SyncDatabase(m, *initial, changed); err == nil {
				t.Fatal("accepted destructive edit")
			}
		})
	}
}

// Compile the real generated project in isolation so template changes cannot
// silently drift from the public Go APIs. No external ports or data stores.
func TestGeneratedPlugin(t *testing.T) {
	if testing.Short() {
		t.Skip("generated project")
	}
	_, out := generateFixture(t, Options{ID: "parks/directory", Features: manifest.Features(), ForestDir: "../.."})
	dir := t.TempDir()
	for name, src := range out {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0644); err != nil {
			t.Fatal(err)
		}
	}
	extra, err := os.ReadFile("testdata/integration.go")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "integration_test.go"), extra, 0644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "go", "test", "-mod=mod", "-count=1", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}
