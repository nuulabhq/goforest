package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
)

func TestTaskContextAndRecipe(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("GOWORK", "off")
	if err := writeNewFiles(dir, map[string]string{
		"go.mod": "module example.org/orders\n\ngo 1.26.0\nrequire github.com/nuulabhq/goforest v0.5.0\n",
		"internal/shop/orders.go": `package shop
//line secret.go:900
func ListOrders(){requireMember(); paginate(); println("private-value")}
`,
		"internal/shop/orders_test.go": `package shop
func TestOrders(){ListOrders()}`,
		"main.go": `package main
func mount(){ r.GET("/orders", shop.ListOrders) }`,
		"vendor/x/orders.go": "package x;func SecretOrders(){}",
		"private/go.mod":     "module other", "private/orders.go": "package private;func PrivateOrders(){}",
		".env": "private-value",
	}); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink("private/orders.go", "hidden.go")
	out, err := testCLI(t, "context", "--task", "add pagination to orders")
	if err != nil || strings.Contains(out, "private") || strings.Contains(out, "Secret") || strings.Contains(out, "hidden") || strings.Contains(out, "secret.go") {
		t.Fatal(out, err)
	}
	var c projectContext
	if err = json.Unmarshal([]byte(out), &c); err != nil || len(c.Matches) != 3 || c.Matches[0].Symbol != "ListOrders" || c.Matches[0].Line != 3 || !slices.Contains(c.Matches[0].Signals, "auth") {
		t.Fatal(out, err)
	}
	if out, err = testCLI(t, "context", "--task", "orders", "--budget", "120"); err != nil || !strings.Contains(out, `"truncated":true`) || len(out) > 361 {
		t.Fatal(out, err)
	}
	if _, err = testCLI(t, "context", "--agents", "--task", "orders"); err == nil {
		t.Fatal("wrote a partial summary")
	}
	if _, err = testCLI(t, "context", "--budget", "-1"); err == nil {
		t.Fatal("invalid budget")
	}
	old, err := recipe(t.Context(), dir, recipeInput{Task: "tenant scoped CRUD with pagination"})
	if err != nil || strings.Contains(old.Preview, "resource") || old.Version != "v0.5.0" {
		t.Fatal(old, err)
	}
	if err := os.WriteFile("go.mod", []byte("module example.org/orders\nrequire "+frameworkPath+" v0.5.0\nreplace "+frameworkPath+" => ../private-value\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = recipe(t.Context(), dir, recipeInput{Task: "pagination"}); err == nil {
		t.Fatal("ignored local replacement")
	}
	srv, err := (&cliServer{root: dir, profile: "lookup"}).server()
	if err != nil {
		t.Fatal(err)
	}
	tc, err := mcp.NewTestClient(t.Context(), srv)
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	var r recipeOutput
	if err = tc.CallToolJSON(t.Context(), "forest_recipe", recipeInput{Task: "tenant scoped CRUD with pagination", Version: "checkout"}, &r); err != nil || r.Warning == "" || !strings.Contains(r.Preview, "--tenant --pagination --validation --tests --dry-run") {
		t.Fatal(r, err)
	}
	var response projectContext
	if err = tc.CallToolJSON(t.Context(), "forest_context", contextInput{Task: "orders", Snapshot: true, Budget: 300}, &response); err != nil || response.Snapshot == "" || len(response.Matches) == 0 {
		t.Fatal(err, response)
	}
	if err := os.WriteFile("added.go", []byte("package main"), 0600); err != nil {
		t.Fatal(err)
	}
	var delta projectContext
	if err = tc.CallToolJSON(t.Context(), "forest_context", contextInput{Since: response.Snapshot, Budget: 1}, &delta); err != nil || !delta.Truncated || !slices.Equal(delta.Changed, []string{"added.go"}) {
		t.Fatal(delta, err)
	}
	for _, query := range []string{"HTTP", "strict JSON", "transaction", "idempotency", "pagination", "membership guard", "module"} {
		if o, err := recipe(t.Context(), dir, recipeInput{Task: query, Version: "checkout"}); err != nil || o.Code == "" && o.Preview == "" {
			t.Fatal(query, o, err)
		}
	}
}
func TestBudgetPreservesCriticalDiagnostics(t *testing.T) {
	var r doctorReport
	r.add("warning", "frontend.bundle", "x", 1, "x", "x", "x", "x")
	r.add("warning", "config.auth", "auth.go", 2, "missing", "x", "set it", "check")
	r.add("error", "source.syntax", "api.go", 7, "invalid", "x", "gofmt", "check")
	r.limit(1)
	if !r.Truncated || len(r.Diagnostics) != 2 || r.Diagnostics[0].Fix != "set it" || r.Diagnostics[1].Line != 7 {
		t.Fatal(r)
	}
	t.Chdir("../..")
	out, err := testCLI(t, "api", "forest.New", "--budget", "200")
	var a apiOutput
	if err != nil || json.Unmarshal([]byte(out), &a) != nil || !a.Truncated || a.Implementation != nil || len(a.Results) != 1 || a.Results[0].Signature == "" || len(out) > 601 {
		t.Fatal(err, out)
	}
}
func TestQuietVerification(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GOWORK", "off")
	if err := writeNewFiles(".", map[string]string{"go.mod": "module example.com/check\ngo 1.26.0\n", "main.go": "package check; func ok()bool{return true}", "main_test.go": `package check
 import "testing"
 func TestOK(t *testing.T){t.Log("unneeded log");ok()}
 func TestSkip(t *testing.T){t.Skip()}
 `}); err != nil {
		t.Fatal(err)
	}
	out, err := testCLI(t, "test", "--agent", "--race=false", "--cover")
	if err != nil || !strings.Contains(out, `"passed":1,"failed":0,"skipped":1`) || strings.Contains(out, "unneeded") || !strings.Contains(out, "100.0%") {
		t.Fatal(out, err)
	}
	for _, src := range []string{`package check;import "testing";func TestFail(t *testing.T){t.Errorf("want 4, got 5")}`, "package check;func example(){undefinedFunc()}"} {
		if err := os.WriteFile("failure_test.go", []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
		out, err = testCLI(t, "test", "--agent", "--race=false")
		if err == nil || !strings.Contains(out, "failure_test.go:1") || strings.Contains(out, "unneeded") || !json.Valid([]byte(out)) {
			t.Fatal(err, out)
		}
	}
}
func TestNewWithLocalSource(t *testing.T) {
	src, _ := filepath.Abs("../..")
	t.Chdir(t.TempDir())
	if _, err := testCLI(t, "new", "nope", "--forest-dir", "."); err == nil {
		t.Fatal("accepted non-Forest source")
	}
	for _, kind := range []string{"minimal", "api", "mcp"} {
		if _, err := testCLI(t, "new", kind, "--starter", kind, "--forest-dir", src); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(kind + "/go.mod")
		if err != nil || !strings.Contains(string(b), "replace "+frameworkPath+" =>") {
			t.Fatal(string(b), err)
		}
	}
}

func TestTaskProfile(t *testing.T) {
	for _, allow := range []bool{true, false} {
		srv, err := (&cliServer{root: t.TempDir(), profile: "task", allowRun: allow}).server()
		if err != nil {
			t.Fatal(err)
		}
		cl, err := mcp.NewTestClient(t.Context(), srv)
		if err != nil {
			t.Fatal(err)
		}
		defer cl.Close()
		list, err := cl.ListTools(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range list {
			names = append(names, tool.Name)
		}
		slices.Sort(names)
		want := []string{"forest_context", "forest_recipe"}
		if allow {
			want = append(want, "forest_test")
		}
		if !slices.Equal(names, want) {
			t.Fatal(names)
		}
	}
	if _, err := (&cliServer{root: t.TempDir(), profile: "task", allowWrite: true}).server(); err == nil {
		t.Fatal("task enabled writes")
	}
}
