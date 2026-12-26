package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
)

func TestBriefTaskContinuation(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("GOWORK", "off")
	var source strings.Builder
	source.WriteString("package shop\n")
	for i := range 23 {
		fmt.Fprintf(&source, "func Parcel%d(){println(\"private-value\")}\n", i)
	}
	if err := writeNewFiles(dir, map[string]string{
		"go.mod":                  "module example.org/shop\nrequire " + frameworkPath + " v0.6.1\nreplace " + frameworkPath + " => ../private-value\n",
		"internal/shop/orders.go": source.String(),
		"unrelated.go":            "package broken; func bad(",
	}); err != nil {
		t.Fatal(err)
	}
	const task, scope = "parcel", "internal/shop"
	contextPage := func(args ...string) (projectContext, string) {
		t.Helper()
		raw, err := testCLI(t, append([]string{"context", "--task", task, "--scope", scope}, args...)...)
		var page projectContext
		if err != nil || json.Unmarshal([]byte(raw), &page) != nil || strings.Contains(raw, "private-value") {
			t.Fatal(err, raw)
		}
		return page, raw
	}
	full, raw := contextPage("--budget", "1200")
	first, summary := contextPage("--brief", "--budget", "1200")
	if len(summary) >= len(raw) || len(first.Locations) != len(full.Matches) || first.NextCursor != full.NextCursor || !first.ForestReplaced || first.ForestVersion != "v0.6.1" || len(first.Matches) != 0 || first.MatchCount != 23 || !slices.Equal(first.Partial, []string{"matches"}) {
		t.Fatal(summary, raw)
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
	seen := map[string]bool{}
	cursor := ""
	for {
		page, encoded := contextPage("--brief", "--cursor", cursor)
		if len(encoded) > 541 || len(page.Locations) == 0 {
			t.Fatal(encoded)
		}
		var got projectContext
		err = cl.CallToolJSON(t.Context(), "forest_context", contextInput{Task: task, Scope: scope, Cursor: cursor, Brief: true}, &got)
		if err != nil || !slices.Equal(page.Locations, got.Locations) || got.NextCursor != page.NextCursor || got.ForestVersion != page.ForestVersion || !got.ForestReplaced {
			t.Fatal(got, err)
		}
		for _, loc := range page.Locations {
			if seen[loc] || !strings.HasPrefix(loc, scope+"/orders.go:") {
				t.Fatal(loc)
			}
			seen[loc] = true
		}
		cursor = page.NextCursor
		if cursor == "" {
			break
		}
	}
	if len(seen) != 23 {
		t.Fatal(seen)
	}
	tiny, _ := contextPage("--brief", "--budget", "5")
	if !slices.Contains(tiny.Partial, "budget") || tiny.NextCursor != "" || !tiny.ForestReplaced {
		t.Fatal(tiny)
	}
	if _, err := testCLI(t, "context", "--brief"); err == nil {
		t.Fatal("brief accepted without a task")
	}
	if err := cl.CallToolJSON(t.Context(), "forest_context", contextInput{Brief: true}, nil); err == nil {
		t.Fatal("brief accepted without a task over MCP")
	}
	t.Setenv("GOWORK", filepath.Join(dir, "go.work"))
	if page, _ := contextPage("--brief"); !page.Workspace {
		t.Fatal("missing workspace warning")
	}
}

func TestSelectiveRecipeReuse(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GOWORK", "off")
	if err := writeNewFiles(dir, map[string]string{
		"go.mod":    "module example.org/orders\nrequire " + frameworkPath + " v0.6.1\n",
		"orders.go": "package orders\nfunc Order1(){}\nfunc Order2(){}\nfunc Order3(){}\nfunc Order4(){}\n",
	}); err != nil {
		t.Fatal(err)
	}
	const task = "refactor existing order module"
	response, err := recipe(t.Context(), dir, recipeInput{Task: task})
	if err != nil || response.Workflow != "go" || response.Preview != "" || len(response.Locations) != 3 || !response.Truncated || response.NextCursor == "" || !slices.Contains(response.Partial, "matches") {
		t.Fatal(response, err)
	}
	var page projectContext
	if err := page.focusPage(t.Context(), dir, task, "", response.NextCursor); err != nil || len(page.Matches) != 1 || page.Matches[0].Symbol != "Order4" {
		t.Fatal(page, err)
	}
}

func TestSelectiveTestPackage(t *testing.T) {
	dir := t.TempDir()
	if err := writeNewFiles(dir, map[string]string{
		"go.mod":                   "module example.org/shop\ngo 1.26.0\n",
		"internal/shop/ok_test.go": "package shop; import \"testing\";func TestOK(t *testing.T){}",
		"excluded/fail_test.go":    "package excluded; import \"testing\";func TestBad(t *testing.T){t.Fatal(\"outside selected package\")}",
		"nested/go.mod":            "module example.org/nested\n",
	}); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("GOWORK", "off")
	raw, err := testCLI(t, "test", "--agent", "--race=false", "./internal/shop")
	if err != nil || !strings.Contains(raw, `"passed":1,"failed":0`) {
		t.Fatal(err, raw)
	}
	c := &cliServer{root: dir, profile: "task", allowRun: true}
	srv, err := c.server()
	if err != nil {
		t.Fatal(err)
	}
	// The test executable isn't the Forest CLI. Go accepts exactly the same
	// 'test ./package' arguments when compact reporting is explicitly off.
	c.binary, err = exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	cl, err := mcp.NewTestClient(t.Context(), srv)
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	off := false
	run := func(pkg string) (cliOutput, error) {
		var out cliOutput
		err := cl.CallToolJSON(t.Context(), "forest_test", checkInput{Package: pkg, Agent: &off}, &out)
		return out, err
	}
	if out, err := run("./internal/shop"); err != nil || !strings.Contains(out.Output, "example.org/shop/internal/shop") {
		t.Fatal(out, err)
	}
	if raw, err := testCLI(t, "test", "--agent", "--race=false"); err == nil || !strings.Contains(raw, "outside selected package") {
		t.Fatal("default must run all packages", err)
	}
	invalid := []string{"../outside", "./../outside", "./nested", "./...", "./internal/../shop", "./go.mod", "./vendor", "-run=TestOK", "./internal/shop -run=TestOK", dir}
	if err := os.Symlink(filepath.Join(dir, "internal/shop"), filepath.Join(dir, "linked")); err == nil {
		invalid = append(invalid, "./linked")
	}
	for _, pkg := range invalid {
		if _, err := run(pkg); err == nil || strings.Contains(err.Error(), "command failed") {
			t.Fatalf("unexpected package execution %q: %v", pkg, err)
		}
	}
}
