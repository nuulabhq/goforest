package builder

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/ai"
	bp "github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/version"
)

func TestReleasedBlueprintUsesTaggedModule(t *testing.T) {
	old := version.Version
	t.Cleanup(func() { version.Version = old })
	version.Version = "v" + version.Release
	_, manifest, err := goModule(nil, Config{})
	if err != nil || !strings.Contains(string(manifest), "require "+forest+" "+version.Version+"\n") || strings.Contains(string(manifest), "replace ") {
		t.Fatalf("released CLI must generate portable module pins: %s (%v)", manifest, err)
	}
}

func testConfig(t *testing.T) (Config, *bp.Document) {
	t.Helper()
	c := Config{Root: t.TempDir(), File: DefaultFile, Save: true, Extras: All}
	task := "Build a multi-tenant ecommerce platform with customers products inventory orders discounts and payments, REST and GraphQL"
	d, err := Plan(t.Context(), Request{Task: task})
	if err != nil {
		t.Fatal(err)
	}
	return c, d
}

func TestIncrementalBuild(t *testing.T) {
	c, d := testConfig(t)
	if len(d.Models) != 7 || !d.GraphQL || !d.REST {
		t.Fatal(d)
	}
	for _, m := range d.Models {
		if m.Tenant != "tenant_id" || len(m.Policy.Read) != 0 {
			t.Fatal(m)
		}
	}
	p, err := Prepare(c, d)
	if err != nil {
		t.Fatal(err)
	}
	if p.Migrations != 1 || len(p.Create) < 15 {
		t.Fatal(p.Create)
	}
	if entries, _ := os.ReadDir(c.Root); len(entries) > 0 {
		t.Fatal("preview wrote files")
	}
	if err = p.Apply(); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(c.Root, c.File)
	if err != nil {
		t.Fatal(err)
	}
	p, err = Prepare(c, loaded)
	if err != nil || len(p.Update)+len(p.Create)+len(p.Remove) != 0 {
		t.Fatal(err, p.Update, p.Create, p.Remove)
	}
	hook := filepath.Join(c.Root, "internal/foresthooks/auth.go")
	if err = os.WriteFile(hook, []byte("private"), 0644); err != nil {
		t.Fatal(err)
	}
	next, err := Plan(t.Context(), Request{Task: "Add multiple warehouses and inventory transfers", Base: loaded})
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Models) != 7 || len(next.Models) != 9 || !next.Models["Inventory"].Fields["warehouse_id"].Nullable {
		t.Fatal(next)
	}
	p, err = Prepare(c, next)
	if err != nil {
		t.Fatal(err)
	}
	if p.Migrations != 2 || !slices.Contains(p.Create, "forest/migrations/000002.sql") || len(p.Blocked) > 0 {
		t.Fatal(p.Blocked, p.Create)
	}
	if err = p.Apply(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(hook); string(b) != "private" {
		t.Fatal("lost custom hook")
	}
	generated := filepath.Join(c.Root, "sdk/forest.js")
	if err = os.Remove(generated); err != nil {
		t.Fatal(err)
	}
	if _, err = Repair(c); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(generated); len(b) == 0 {
		t.Fatal("file not restored")
	}
	if err = os.WriteFile(generated, []byte("// manual edits"), 0644); err != nil {
		t.Fatal(err)
	}
	p, err = Prepare(c, next)
	if err != nil || p.Apply() == nil || len(p.Blocked) == 0 {
		t.Fatal(err, p.Blocked)
	}
	if _, err = Repair(c); err == nil {
		t.Fatal("repaired edited file")
	}
	if b, _ := os.ReadFile(generated); string(b) != "// manual edits" {
		t.Fatal("lost custom code")
	}
}

func TestWriteBoundaries(t *testing.T) {
	c, d := testConfig(t)
	p, err := Prepare(c, d)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(c.Root, "go.mod"), []byte("module scratch\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if p.Apply() == nil {
		t.Fatal("applied stale preview")
	}
	if _, err = os.Stat(filepath.Join(c.Root, DefaultFile)); !os.IsNotExist(err) {
		t.Fatal("partial write")
	}
	if err = os.Symlink(t.TempDir(), filepath.Join(c.Root, "sdk")); err == nil {
		if _, err = Prepare(c, d); err == nil {
			t.Fatal("followed symlink")
		}
	}
	for _, file := range []string{"../file.json", "/app.json", "forest/blueprint.lock.json", "x\\y.json", ".git/hooks/post-receive"} {
		if err = Save(c.Root, file, d, nil, nil); err == nil {
			t.Fatal(file)
		}
	}
}

func TestBlockedChange(t *testing.T) {
	c, d := testConfig(t)
	p, err := Prepare(c, d)
	if err != nil {
		t.Fatal(err)
	}
	if err = p.Apply(); err != nil {
		t.Fatal(err)
	}
	delete(d.Models["Customer"].Fields, "email")
	p, err = Prepare(c, d)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Blocked) == 0 || p.Apply() == nil || p.SQL != "" {
		t.Fatal(p.Blocked, p.SQL)
	}
}

func TestAIProposal(t *testing.T) {
	base, err := bp.Decode([]byte(`models: {Author: {fields: {name: {type: string, default: "'hidden-value'"}, password: string}}}`))
	if err != nil {
		t.Fatal(err)
	}
	fake := ai.NewFakeModel().RespondText(`{"models":{"Book":{"fields":{"title":"string"},"relations":{"author":"Author"}}},"questions":["Who owns a book?"]}`)
	d, err := Plan(t.Context(), Request{Task: "add books", Model: fake, Base: base})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Questions) != 1 || d.Models["Book"].Fields["author_id"].Type != "bigint" {
		t.Fatal(d)
	}
	if calls := fake.Calls(); len(calls) != 1 || strings.Contains(string(jsonBytes(calls)), "hidden-value") || strings.Contains(string(jsonBytes(calls)), "password") {
		t.Fatal("unexpected input")
	}
	p, err := Prepare(Config{Root: t.TempDir()}, d)
	if err != nil || p.Apply() == nil {
		t.Fatal("question should block writes", err)
	}
	for _, response := range []string{`{"models":{"X":{"fields":{"bad":"unknown"}}}}`, `{"models":{"X":{"policy":{"read":["public"]}}}}`, `{"models":{"X":{"sql":"DROP TABLE"}}}`} {
		if _, err := Plan(t.Context(), Request{Task: "new entity", Model: ai.NewFakeModel().RespondText(response)}); err == nil {
			t.Error("accepted untrusted output", response)
		}
	}
}

func TestPlanKeepsTransport(t *testing.T) {
	d, err := Plan(t.Context(), Request{Task: "Create a GraphQL Forest project with tasks"})
	if err != nil || d.REST || !d.GraphQL {
		t.Fatal(d, err)
	}
}
