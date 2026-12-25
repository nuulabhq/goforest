package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/internal/apicatalog"
	"github.com/nuulabhq/goforest/mcp"
)

func testAPIRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module " + frameworkPath + "\n\ngo 1.26\n",
		"app.go": `package forest
type App struct{}
func (a *App) ListenContext() {}
func New() *App { panic("PRIVATE") }
`,
		"ai/ai.go": `package ai

// Answer returns a trail report.
func Answer(s string) string { panic("PRIVATE") }

func CheckoutOnly() {}
`,
		"ai/ai_test.go": `package ai_test
import (
	"testing"
	"github.com/nuulabhq/goforest/ai"
)

func TestExample(t *testing.T) {
	ai.Answer("park")
}
`,
		"mcp/tools/tool.go":         "package tools\ntype Tool struct{}\n",
		".env":                      "PRIVATE",
		"private/go.mod":            "module private",
		"private/private.go":        "package private\nfunc Private(){}",
		"reference/project/main.go": "PRIVATE",
		"internal/private.go":       "PRIVATE",
		"cmd/tool/app.go":           "PRIVATE",
	}
	for _, version := range []string{"v0.4.0", "v0.5.0"} {
		field := "n int"
		if version == "v0.4.0" {
			field = "b bool"
		}
		packages, err := apicatalog.Build(map[string][]byte{"ai/ai.go": []byte("package ai\nfunc Answer(" + field + "){}\n")})
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(apicatalog.Release{Version: version, Packages: packages})
		files["docs/.cache/forest-api/"+version+".json"] = string(data)
	}
	if err := writeNewFiles(root, files); err != nil {
		t.Fatal(err)
	}
	return root
}

func apiTestOutput(t *testing.T, args ...string) apiOutput {
	t.Helper()
	raw, err := testCLI(t, append([]string{"api", "--json"}, args...)...)
	var out apiOutput
	if err != nil || strings.Contains(raw, "PRIVATE") || json.Unmarshal([]byte(raw), &out) != nil || out.Results == nil {
		t.Fatal(raw, err)
	}
	return out
}

func TestAPICheckoutLookup(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("PATH", "")
	root := testAPIRoot(t)
	t.Chdir(root)
	for _, query := range []string{"ai.Answer", frameworkPath + "/ai.Answer", "ai#Answer", "trail report"} {
		out := apiTestOutput(t, query)
		if out.Version != "checkout" || out.Provenance != "source-tree" || out.Total != 1 || len(out.Results) != 1 {
			t.Fatal(query, out)
		}
		r := out.Results[0]
		if r.Symbol != "ai.Answer" || r.ImportPath != frameworkPath+"/ai" || r.Signature != "func Answer(s string) string" || r.Doc != "Answer returns a trail report." || r.Source != "ai/ai.go#L4" || r.Example == nil || r.Example.Code != `ai.Answer("park")` {
			t.Fatal(r)
		}
	}
	for _, query := range []string{"App.ListenContext", "forest.App.ListenContext", frameworkPath + ".App.ListenContext", "mcp/tools.Tool"} {
		if out := apiTestOutput(t, query); out.Total != 1 {
			t.Fatal(query, out)
		}
	}
	for _, query := range []string{"ai.Missing", "ai.answer", "private.Private", "forest.Answer", "../../.env"} {
		if out := apiTestOutput(t, query); out.Total != 0 {
			t.Fatal(query, out)
		}
	}
	first := apiTestOutput(t, "ai", "--limit", "1")
	last := apiTestOutput(t, "ai", "--limit", "1", "--offset", "1")
	if first.Total != 2 || first.NextOffset != 1 || last.NextOffset != 0 || len(first.Results) != 1 || len(last.Results) != 1 || first.Results[0].Symbol == last.Results[0].Symbol {
		t.Fatal(first, last)
	}
	if raw, err := testCLI(t, "api", "ai.Answer"); err != nil || !strings.Contains(raw, "TestExample") || !strings.Contains(raw, "ai/ai.go#L4") {
		t.Fatal(raw, err)
	}
	if out := apiTestOutput(t, "ai.CheckoutOnly", "--version", "v0.5.0"); out.Total != 0 || out.Provenance != "tag-snapshot" {
		t.Fatal(out)
	}
}

func TestAPISelectsVersion(t *testing.T) {
	t.Setenv("PATH", "")
	t.Setenv("GOWORK", "auto")
	t.Setenv("GOMODCACHE", t.TempDir())
	root := testAPIRoot(t)
	project := t.TempDir()
	mod := "module example.org/project\ngo 1.26\nrequire (\n" + frameworkPath + " v0.5.0\n)\n"
	if err := os.WriteFile(filepath.Join(project, "go.mod"), []byte(mod), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	lookup := func(args ...string) apiOutput {
		return apiTestOutput(t, append([]string{"ai.Answer", "--api-dir", root}, args...)...)
	}
	r := lookup()
	if r.RequiredVersion != "v0.5.0" || r.Version != "v0.5.0" || r.Provenance != "tag-snapshot" || r.Results[0].Signature != "func Answer(n int)" || r.Warning != "" {
		t.Fatal(r)
	}
	if x := lookup("--version", "v0.4.0"); x.Warning == "" || x.Results[0].Signature != "func Answer(b bool)" {
		t.Fatal(x)
	}
	if x := lookup("--version", "checkout"); x.Warning == "" || x.Results[0].Signature != "func Answer(s string) string" {
		t.Fatal(x)
	}
	if _, err := testCLI(t, "api", "ai.Answer"); !errors.Is(err, errAPIUnavailable) {
		t.Fatal("silent checkout fallback", err)
	}
	cache := filepath.Join(os.Getenv("GOMODCACHE"), frameworkPath+"@v0.5.0")
	if err := writeNewFiles(cache, map[string]string{"go.mod": "module " + frameworkPath + "\n", "ai/answer.go": "package ai\nfunc Answer(n int){}"}); err != nil {
		t.Fatal(err)
	}
	if x := apiTestOutput(t, "ai.Answer"); x.Provenance != "module-cache" || x.Version != "v0.5.0" || x.Results[0].Signature != "func Answer(n int)" {
		t.Fatal(x)
	}
	if err := os.WriteFile("go.work", []byte("PRIVATE"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := testCLI(t, "api", "ai.Answer", "--api-dir", root); err == nil {
		t.Fatal("guessed version in a workspace")
	}
	if x := lookup("--version", "v0.5.0"); x.Warning == "" {
		t.Fatal(x)
	}
	t.Setenv("GOWORK", "off")
	if x := lookup(); x.Warning != "" {
		t.Fatal(x)
	}
	if err := os.WriteFile("go.mod", []byte(mod+"replace "+frameworkPath+" => ../PRIVATE\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := testCLI(t, "api", "ai.Answer", "--api-dir", root); err == nil || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal("guessed or exposed replacement", err)
	}
	if x := lookup("--version", "checkout"); !x.Replaced || x.Warning == "" {
		t.Fatal(x)
	}
}

func TestAPIReadOnlyMCP(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root, workspace := testAPIRoot(t), t.TempDir()
	if err := writeNewFiles(workspace, map[string]string{
		"app/go.mod":    "module app\nrequire " + frameworkPath + " v0.4.0\n",
		"app/main.go":   "package main\nfunc main(){panic(\"PRIVATE\")}\n",
		"custom/go.mod": "module app\nrequire " + frameworkPath + " v0.4.0\nreplace " + frameworkPath + " => ../PRIVATE\n",
	}); err != nil {
		t.Fatal(err)
	}
	for _, apiDir := range []string{"", root} {
		srv, err := (&cliServer{root: workspace, readOnly: true, apiDir: apiDir}).server()
		if err != nil {
			t.Fatal(err)
		}
		tc, err := mcp.NewTestClient(t.Context(), srv)
		if err != nil {
			t.Fatal(err)
		}
		defer tc.Close()
		tools, err := tc.ListTools(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, tool := range tools {
			if tool.Name != "forest_api" {
				continue
			}
			found = true
			if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint || tool.Annotations.OpenWorldHint == nil || *tool.Annotations.OpenWorldHint {
				t.Fatal("unsafe annotations")
			}
		}
		if found != (apiDir != "") {
			t.Fatal("unexpected API tool availability", found)
		}
		if !found {
			continue
		}
		// Existing server is a snapshot even if the checkout subsequently changes.
		if err := os.WriteFile(filepath.Join(root, "ai", "ai.go"), []byte("PRIVATE"), 0600); err != nil {
			t.Fatal(err)
		}
		get := func(in apiInput) (apiOutput, error) {
			var out apiOutput
			err := tc.CallToolJSON(t.Context(), "forest_api", in, &out)
			return out, err
		}
		answer, err := get(apiInput{Project: "app", Query: "ai.Answer"})
		if err != nil || answer.Version != "v0.4.0" || answer.Results[0].Signature != "func Answer(b bool)" {
			t.Fatal(answer, err)
		}
		x, err := get(apiInput{Project: "custom", Query: "ai.Answer", Version: "checkout"})
		if err != nil || x.Warning == "" || !x.Replaced || x.Results[0].Example == nil {
			t.Fatal(x, err)
		}
		for _, in := range []apiInput{
			{Project: "custom", Query: "ai.Answer"}, {Project: "../app", Query: "ai.Answer"}, {Project: "app", Query: "ai.Answer", Version: "../PRIVATE"},
			{Project: "app", Query: "ai.Answer", Version: "v3.3.3"}, {Project: "app", Query: "ai", Limit: 12}, {Project: "app", Query: "ai", Offset: 10},
			{Project: "app", Query: strings.Repeat("q", 257)}, {Project: "app", Query: "ai", Offset: -1}, {Project: "app"},
		} {
			if _, err := get(in); err == nil || strings.Contains(err.Error(), "PRIVATE") {
				t.Fatalf("accepted invalid request: %#v: %v", in, err)
			}
		}
	}
}

func TestAPISourceBoundaries(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root := testAPIRoot(t)
	if _, err := loadAPI(t.TempDir(), ""); err == nil {
		t.Fatal("accepted invalid source root")
	}
	if err := os.WriteFile(filepath.Join(root, "docs/.cache/forest-api/v0.5.0.json"), []byte(`{"version":"v0.4.0"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAPI(root, ""); err == nil {
		t.Fatal("accepted mismatched snapshot")
	}
	if err := os.WriteFile(filepath.Join(root, "api.go"), []byte("package forest\nfunc Invalid(){PRIVATE"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadAPI(root, "checkout"); err == nil || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal("exposed source", err)
	}
	external := t.TempDir()
	if err := writeNewFiles(external, map[string]string{"other.go": "package forest\nfunc Leaked(){}"}); err != nil {
		t.Fatal(err)
	}
	root = testAPIRoot(t)
	if err := os.Symlink(filepath.Join(external, "other.go"), filepath.Join(root, "other.go")); err != nil {
		t.Skip("symlinks unavailable")
	}
	t.Chdir(root)
	if out := apiTestOutput(t, "forest.Leaked"); out.Total != 0 {
		t.Fatal("indexed external source")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	lib, err := loadAPI(root, "checkout")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lib["checkout"].lookup(ctx, apiInput{Query: "New"}, apiOutput{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
