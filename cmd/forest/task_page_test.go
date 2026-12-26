package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
)

func TestTaskScanContinuation(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	files := map[string]string{"go.mod": "module example.org/app\n", "late/result.go": "package late;func FindParcel(){}", "separate/go.mod": "module example.org/nested", "separate/x.go": "package separate;func Hidden(){}"}
	for i := range 515 {
		files[fmt.Sprintf("early/file%03d.go", i)] = "package early;func Example(){}"
	}
	if err := writeNewFiles(dir, files); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("late", "alias"); err != nil {
		t.Fatal(err)
	}
	lookup := func(args ...string) projectContext {
		t.Helper()
		out, err := testCLI(t, append([]string{"context", "--task"}, args...)...)
		var c projectContext
		if err != nil || json.Unmarshal([]byte(out), &c) != nil {
			t.Fatal(out, err)
		}
		return c
	}
	first := lookup("parcel")
	if first.NextCursor == "" || len(first.Matches) != 0 || strings.Join(first.Partial, ",") != "files" {
		t.Fatal(first)
	}
	second := lookup("parcel", "--cursor", first.NextCursor)
	if len(second.Matches) != 1 || second.NextCursor != "" || second.Truncated {
		t.Fatal(second)
	}
	if p := lookup("late"); len(p.Matches) == 0 || p.Matches[0].File != "late/result.go" {
		t.Fatal(p)
	}
	srv, err := (&cliServer{root: dir, profile: "task"}).server()
	if err != nil {
		t.Fatal(err)
	}
	cl, err := mcp.NewTestClient(t.Context(), srv)
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	for _, in := range []contextInput{{Task: "parcel", Scope: "late"}, {Task: "parcel", Cursor: first.NextCursor}} {
		var got projectContext
		if err := cl.CallToolJSON(t.Context(), "forest_context", in, &got); err != nil || len(got.Matches) != 1 || got.Truncated {
			t.Fatal(got, err)
		}
	}
	for _, scope := range []string{"alias", "separate", "../other", "/", "early/../late", ".git", "vendor", "node_modules"} {
		if _, err := testCLI(t, "context", "--task", "test", "--scope", scope); err == nil {
			t.Fatal(scope)
		}
	}
	if _, err := testCLI(t, "context", "--task", "another", "--cursor", first.NextCursor); err == nil {
		t.Fatal("reused cursor")
	}
}

func TestTaskMatchContinuation(t *testing.T) {
	t.Chdir(t.TempDir())
	var source strings.Builder
	source.WriteString("package example\n")
	for i := range 25 {
		fmt.Fprintf(&source, "func Parcel%d(){}\n", i)
	}
	if err := writeNewFiles(".", map[string]string{"go.mod": "module example.org/app", "parcel.go": source.String()}); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	cursor := ""
	for {
		out, err := testCLI(t, "context", "--task", "parcel", "--budget", "205", "--cursor", cursor)
		var c projectContext
		if err != nil || json.Unmarshal([]byte(out), &c) != nil || len(c.Matches) == 0 {
			t.Fatal(out, err)
		}
		for _, m := range c.Matches {
			if seen[m.Symbol] {
				t.Fatal("duplicate", m.Symbol)
			}
			seen[m.Symbol] = true
		}
		cursor = c.NextCursor
		if cursor == "" {
			break
		}
	}
	if len(seen) != 25 {
		t.Fatal(len(seen))
	}
}

func TestRecipeWorkflowRecommendation(t *testing.T) {
	dir := t.TempDir()
	if err := writeNewFiles(dir, map[string]string{"go.mod": "module example.org/empty\n\ngo 1.26.0\n"}); err != nil {
		t.Fatal(err)
	}
	for task, want := range map[string]string{"strict JSON": "go", "add tenant CRUD": "generate", "refactor existing module": "inspect", "transaction": "inspect"} {
		got, err := recipe(t.Context(), dir, recipeInput{Task: task, Version: "checkout"})
		if err != nil || got.Workflow != want {
			t.Fatal(task, got, err)
		}
	}
	for _, run := range []bool{false, true} {
		s, err := (&cliServer{root: dir, profile: "task", allowRun: run}).server()
		if err != nil {
			t.Fatal(err)
		}
		cl, err := mcp.NewTestClient(t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		defer cl.Close()
		var r recipeOutput
		err = cl.CallToolJSON(t.Context(), "forest_recipe", recipeInput{Task: "transaction", Version: "checkout"}, &r)
		if err != nil || r.Workflow != "forest_context" || (r.Check == "forest_test") != run {
			t.Fatal(r, err)
		}
	}
}
