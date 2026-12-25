package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
)

func TestAgentNotesPreserveProject(t *testing.T) {
	dir := t.TempDir()
	notes := filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(notes, []byte("Team policy\n"), 0600); err != nil {
		t.Fatal(err)
	}
	p := projectContext{Module: "example.org/trail", Kind: "api", Modules: []string{"support"}}
	if err := syncAgentNotes(dir, p); err != nil {
		t.Fatal(err)
	}
	p.Modules = []string{"orders"}
	if err := syncAgentNotes(dir, p); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(notes)
	if err != nil || !strings.HasPrefix(string(got), "Team policy\n") || strings.Count(string(got), "orders") != 1 || strings.Contains(string(got), "support") {
		t.Fatal(string(got), err)
	}
	if err := os.WriteFile(notes, []byte("<!-- forest:context -->"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := syncAgentNotes(dir, p); err == nil {
		t.Fatal("replaced incomplete managed block")
	}
}

func TestAgentContextSnapshot(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	if err := writeNewFiles(dir, map[string]string{"go.mod": doctorManifest, "main.go": "package main", "remove.go": "package main", "other/go.mod": doctorManifest}); err != nil {
		t.Fatal(err)
	}
	srv, err := (&cliServer{root: dir}).server()
	if err != nil {
		t.Fatal(err)
	}
	client, err := mcp.NewTestClient(ctx, srv)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	list, err := client.ListTools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range list {
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("unsafe default %s", tool.Name)
		}
	}
	var first, delta, same projectContext
	if err = client.CallToolJSON(ctx, "forest_context", contextInput{Snapshot: true}, &first); err != nil || first.Snapshot == "" {
		t.Fatal(first, err)
	}
	if err = client.CallToolJSON(ctx, "forest_context", contextInput{Project: "other", Since: first.Snapshot}, &delta); err == nil {
		t.Fatal("cross-project cursor accepted")
	}
	if err = os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main(){}"), 0644); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(dir, "remove.go")); err != nil {
		t.Fatal(err)
	}
	if err = writeNewFiles(dir, map[string]string{"added.go": "package main", ".env": "PRIVATE=1", ".hidden/debug.go": "package hidden"}); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(filepath.Join(dir, ".env"), filepath.Join(dir, "linked.go"))
	if err = client.CallToolJSON(ctx, "forest_context", contextInput{Since: first.Snapshot}, &delta); err != nil || !slices.Equal(delta.Changed, []string{"added.go", "main.go"}) || !slices.Equal(delta.Removed, []string{"remove.go"}) {
		t.Fatal(delta, err)
	}
	if err = client.CallToolJSON(ctx, "forest_context", contextInput{Since: delta.Snapshot}, &same); err != nil || !same.Unchanged {
		t.Fatal(same, err)
	}
}

func TestAgentProfiles(t *testing.T) {
	dir := t.TempDir()
	for _, s := range []*cliServer{{root: dir, profile: "lookup", allowRun: true}, {root: dir, readOnly: true, allowWrite: true}, {root: dir, profile: "code", allowDeploy: true}, {root: dir, profile: "unknown"}} {
		if _, err := s.server(); err == nil {
			t.Fatal("invalid combination accepted")
		}
	}
	for _, name := range []string{"lookup", "code"} {
		c := cliServer{root: dir, profile: name, allowRun: name == "code"}
		srv, e := c.server()
		if e != nil {
			t.Fatal(e)
		}
		client, e := mcp.NewTestClient(t.Context(), srv)
		if e != nil {
			t.Fatal(e)
		}
		defer client.Close()
		tools, e := client.ListTools(t.Context())
		if e != nil {
			t.Fatal(e)
		}
		var names []string
		for _, tool := range tools {
			names = append(names, tool.Name)
		}
		if !c.compact || !slices.Contains(names, "forest_context") || slices.Contains(names, "forest_new") || slices.Contains(names, "forest_commands") || slices.Contains(names, "forest_deploy_plan") || slices.Contains(names, "forest_test") != c.allowRun {
			t.Fatal(names)
		}
	}
}
