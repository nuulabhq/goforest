package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/internal/apicatalog"
	"github.com/nuulabhq/goforest/mcp"
)

// Check the actual package files compiled by go test. The CLI may not launch a
// Go tool, read an app's example files or depend on the docs server at runtime.
func TestAPICompleteImplementations(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("PATH", "")
	t.Chdir("../..")
	for query, want := range map[string]struct{ dir, run string }{
		"mcp.AddTool":          {"mcp", "go run ."},
		"forest.StrictJSON":    {"shelves", "go run ."},
		"forest.New":           {"http", "go run ."},
		"ai.GenerateText":      {"ai", "go run ."},
		"forest.HandleJSON":    {"quotes", "PRINT_KEY=demo-key go run ."},
		"forest.HeaderGuard":   {"quotes", "PRINT_KEY=demo-key go run ."},
		"auth.TenantGuard":     {"tenants", "STUDIO_TOKEN=demo-token go run ."},
		"forest.TenantSession": {"tenants", "STUDIO_TOKEN=demo-token go run ."},
	} {
		out := apiTestOutput(t, query)
		ex := out.Implementation
		if out.Version != checkoutAPI || out.Provenance != "source-tree" || out.Total != 1 || ex == nil || ex.Source != "cmd/forest/internal/apiexamples/"+want.dir || ex.Test != "go test ." || ex.Run != want.run || len(ex.Files) != 2 {
			t.Fatalf("missing implementation for %s: %+v", query, out)
		}
		for i, name := range []string{"main.go", "main_test.go"} {
			source, err := os.ReadFile(filepath.Join(ex.Source, name))
			if err != nil || ex.Files[i].Name != name || ex.Files[i].Code != string(source) {
				t.Errorf("incomplete %s for %s: %v", name, query, err)
			}
		}
	}
}

func TestAPIHTTPExamplesRequireNewDeclarations(t *testing.T) {
	lib, err := loadAPI("../..", checkoutAPI)
	if err != nil {
		t.Fatal(err)
	}
	// Model a release through v0.5.0, retaining the shared HTTP declarations.
	edition := lib[checkoutAPI]
	newNames := []string{"forest.HandleJSON", "forest.HeaderGuard", "auth.TenantGuard", "forest.TenantSession"}
	for i := range edition.packages {
		p := &edition.packages[i]
		p.Symbols = slices.DeleteFunc(p.Symbols, func(s apicatalog.Symbol) bool {
			return slices.Contains(newNames, p.Meta.Key+"."+s.ID)
		})
	}
	for _, query := range append(newNames, "forest.Router.POST", "auth.SetPrincipal", "JSON validation", "tenant guard") {
		out, err := edition.lookup(t.Context(), apiInput{Query: query, Example: new(true)}, apiOutput{})
		if err != nil || out.Implementation != nil || (slices.Contains(newNames, query) && out.Total != 0) {
			t.Errorf("%s returned an unsupported example or declaration: %+v, %v", query, out, err)
		}
	}
}

// Use a temporary snapshot so the test also runs without any local Git tags,
// dependency cache or previously generated Nuxt data.
func newAPIExampleSource(t *testing.T) string {
	t.Helper()
	root := testAPIRoot(t)
	lib, err := loadAPI("../..", checkoutAPI)
	if err != nil {
		t.Fatal(err)
	}
	pkgs := slices.DeleteFunc(lib[checkoutAPI].packages, func(p apicatalog.Package) bool { return p.Meta.Key != "mcp" })
	save := func(tag string) {
		data, err := json.Marshal(apicatalog.Release{Version: tag, Packages: pkgs})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "docs/.cache/forest-api", tag+".json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	save("v0.0.3")
	symbols := pkgs[0].Symbols
	idx := slices.IndexFunc(symbols, func(s apicatalog.Symbol) bool { return s.ID == "NewTestClient" })
	if idx < 0 {
		t.Fatal("NewTestClient missing from checkout")
	}
	symbols[idx].Code = "func NewTestClient()"
	save("v0.0.2")
	pkgs[0].Symbols = slices.Delete(symbols, idx, idx+1)
	save("v0.0.1")
	return root
}

func TestAPIExampleSelection(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("PATH", "")
	root := newAPIExampleSource(t)
	t.Chdir(root)
	args := []string{"--version", "v0.0.3"}
	for _, tc := range []struct {
		query string
		flags []string
		want  bool
	}{
		{"mcp.AddTool", nil, true},
		{frameworkPath + "/mcp#ReadOnly", nil, true},
		{"mcp.AddTool", []string{"--example=false"}, false},
		{"mcp", nil, false},
		{"mcp", []string{"--example", "--limit", "1"}, true},
		{"typed read-only MCP tool", []string{"--example"}, true},
		{"mcp.addTool", []string{"--example"}, false},
		{"mcp.NotAvailable", []string{"--example"}, false},
	} {
		out := apiTestOutput(t, append(append([]string{tc.query}, args...), tc.flags...)...)
		if (out.Implementation != nil) != tc.want {
			t.Fatal(tc, out)
		}
		if tc.want && out.Results[0].Symbol != "mcp.AddTool" && out.Results[0].Symbol != "mcp.ReadOnly" {
			t.Fatal("unrelated result", tc, out)
		}
	}
	for _, tag := range []string{"v0.0.1", "v0.0.2"} {
		out := apiTestOutput(t, "mcp.AddTool", "--example", "--version", tag)
		if out.Implementation != nil || out.Total != 1 || out.Results[0].Symbol != "mcp.AddTool" {
			t.Fatal("incompatible example", tag, out)
		}
	}
	txt, err := testCLI(t, "api", "mcp.AddTool", "--version", "v0.0.3")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--- main.go ---", "mcp.ReadOnly()", "mcp.OpenWorld(false)", "ServeStdio", "--- main_test.go ---", "mcp.NewTestClient", "CallToolJSON", "go test ."} {
		if !strings.Contains(txt, want) {
			t.Errorf("missing %s in CLI output", want)
		}
	}
}

func TestAPIImplementationReadOnlyMCP(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("PATH", "")
	root, workspace := newAPIExampleSource(t), t.TempDir()
	if err := writeNewFiles(workspace, map[string]string{
		"app/go.mod":                           "module park\ngo 1.26.0\nrequire " + frameworkPath + " v0.0.3\n",
		"app/main.go":                          "package main\nfunc init(){panic(\"PRIVATE\")}\n",
		"app/internal/apiexamples/mcp/main.go": "PRIVATE",
	}); err != nil {
		t.Fatal(err)
	}
	srv, err := (&cliServer{root: workspace, apiDir: root, readOnly: true}).server()
	if err != nil {
		t.Fatal(err)
	}
	client, err := mcp.NewTestClient(t.Context(), srv)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	for _, tc := range []struct {
		args map[string]any
		want bool
	}{
		{map[string]any{"query": "mcp.AddTool"}, true},
		{map[string]any{"query": "mcp.AddTool", "example": false}, false},
		{map[string]any{"query": "mcp", "example": true, "limit": 1}, true},
		{map[string]any{"query": "mcp.AddTool", "version": "v0.0.1", "example": true}, false},
	} {
		tc.args["project"] = "app"
		var out apiOutput
		if err := client.CallToolJSON(t.Context(), "forest_api", tc.args, &out); err != nil {
			t.Fatal(err)
		}
		if out.RequiredVersion != "v0.0.3" || out.Provenance != "tag-snapshot" || (out.Implementation != nil) != tc.want {
			t.Fatal(tc, out)
		}
		if tc.want && (len(out.Implementation.Files) != 2 || !strings.Contains(out.Implementation.Files[0].Code, "mcp.ReadOnly()") || !strings.Contains(out.Implementation.Files[1].Code, "mcp.NewTestClient")) {
			t.Fatal("incomplete MCP response", out)
		}
	}
}
