package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/blueprint/dbconn"
	"github.com/nuulabhq/goforest/cmd/forest/internal/builder"
	"github.com/nuulabhq/goforest/mcp"
)

func TestBlueprintProfile(t *testing.T) {
	root := t.TempDir()
	for _, test := range []struct {
		write, run bool
		want       int
	}{{false, false, 7}, {true, false, 9}, {false, true, 8}, {true, true, 11}} {
		srv, err := (&cliServer{root: root, profile: "blueprint", allowWrite: test.write, allowRun: test.run}).server()
		if err != nil {
			t.Fatal(err)
		}
		client, err := mcp.NewTestClient(t.Context(), srv)
		if err != nil {
			t.Fatal(err)
		}
		list, err := client.ListTools(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range list {
			names = append(names, tool.Name)
		}
		if len(names) != test.want || slices.Contains(names, "forest_build") != test.write || slices.Contains(names, "forest_build_verify") != test.run || slices.Contains(names, "forest_build_repair") != (test.write && test.run) {
			t.Fatal(names)
		}
		client.Close()
	}
	for _, c := range []*cliServer{{root: root, profile: "full", schemaDialect: "sqlite"}, {root: root, profile: "blueprint", allowDatabase: true, allowRun: true}, {root: root, profile: "blueprint", allowWrite: true, readOnly: true}} {
		if _, err := c.server(); err == nil {
			t.Fatal("unsafe profile accepted")
		}
	}
}

func TestMCPBlueprintBuild(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	srv, err := (&cliServer{root: root, profile: "blueprint", allowWrite: true, allowRun: true}).server()
	if err != nil {
		t.Fatal(err)
	}
	client, err := mcp.NewTestClient(ctx, srv)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var plan, checked blueprintResult
	in := blueprintInput{Task: "build a project with users and tasks", REST: true, GraphQL: true, Include: []string{"tests", "sdk"}, Read: []string{"Task:admin:id,title,completed"}}
	if err = client.CallToolJSON(ctx, "forest_plan", in, &plan); err != nil || plan.ID == "" {
		t.Fatal(err, plan)
	}
	if err = client.CallToolJSON(ctx, "forest_plan_validate", blueprintRef{ID: plan.ID, Details: true}, &checked); err != nil || !strings.Contains(checked.Document, "assignee_id") {
		t.Fatal(err, checked)
	}
	var p builder.Preview
	var applied blueprintReceipt
	if err = client.CallToolJSON(ctx, "forest_build", blueprintApply{ID: plan.ID, Digest: "guess"}, &applied); err == nil {
		t.Fatal("allowed unreviewed build")
	}
	if err = client.CallToolJSON(ctx, "forest_plan_diff", blueprintRef{ID: plan.ID}, &p); err != nil || p.ID == "" || p.SQL != "" || p.Readable != 1 {
		t.Fatal(err, p.ID, p.Readable)
	}
	if files, _ := os.ReadDir(root); len(files) > 0 {
		t.Fatal("preview wrote files")
	}
	mod := filepath.Join(root, "go.mod")
	if err = os.WriteFile(mod, []byte("module example.org/changed\n\ngo 1.26.0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err = client.CallToolJSON(ctx, "forest_build", blueprintApply{ID: plan.ID, Digest: p.ID}, &applied); err == nil {
		t.Fatal("accepted stale digest")
	}
	if err = client.CallToolJSON(ctx, "forest_plan_diff", blueprintRef{ID: plan.ID}, &p); err != nil {
		t.Fatal(err)
	}
	if err = client.CallToolJSON(ctx, "forest_build", blueprintApply{ID: plan.ID, Digest: p.ID}, &applied); err != nil || applied.Created == 0 {
		t.Fatal(err, applied.Created)
	}
	var status builder.Preview
	if err = client.CallToolJSON(ctx, "forest_build_status", struct{}{}, &status); err != nil || len(status.Update)+len(status.Create) > 0 {
		t.Fatal(err, status.Update, status.Create)
	}
	if testing.Short() {
		return
	}
	t.Setenv("FOREST_SCHEMA_URL", "never-forward")
	if err = os.WriteFile(filepath.Join(root, "privacy_test.go"), []byte("package project\nimport (\"os\";\"testing\")\nfunc TestPrivacy(t *testing.T){if os.Getenv(\"FOREST_SCHEMA_URL\")!=\"\"{t.Fatal(\"leaked database settings\")}}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var report testReport
	if err = client.CallToolJSON(ctx, "forest_build_verify", struct{}{}, &report); err != nil || report.Passed < 3 || report.Failed > 0 {
		t.Fatal(err, report)
	}
	sdk := filepath.Join(root, "sdk", "forest.js")
	if err = os.Remove(sdk); err != nil {
		t.Fatal(err)
	}
	if err = client.CallToolJSON(ctx, "forest_build_repair", struct{}{}, &report); err != nil || report.Failed != 0 {
		t.Fatal(err, report)
	}
	if _, err = os.Stat(sdk); err != nil {
		t.Fatal(err)
	}
}

func bpFixture(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "shop.db")
	db, err := dbconn.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{"CREATE TABLE customers (id INTEGER PRIMARY KEY, name TEXT NOT NULL, password_hash TEXT DEFAULT 'private-default')", "INSERT INTO customers(name) VALUES ('private-row')", "CREATE TABLE orders(id INTEGER PRIMARY KEY,customer_id INTEGER NOT NULL REFERENCES customers(id))"} {
		if _, err = db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return file
}

func TestMCPBlueprintInspect(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	t.Setenv("FOREST_SCHEMA_URL", bpFixture(t))
	srv, err := (&cliServer{root: root, profile: "blueprint", schemaDialect: "sqlite", allowWrite: true}).server()
	if err != nil {
		t.Fatal(err)
	}
	client, err := mcp.NewTestClient(ctx, srv)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var catalog, plan blueprintResult
	if err = client.CallToolJSON(ctx, "forest_schema_inspect", map[string]any{"details": true}, &catalog); err != nil || len(catalog.Models) != 2 || strings.Contains(catalog.Document, "private-") || strings.Contains(catalog.Document, os.Getenv("FOREST_SCHEMA_URL")) {
		t.Fatal(err, catalog)
	}
	if err = client.CallToolJSON(ctx, "forest_plan", blueprintInput{Base: catalog.ID, REST: true, Read: []string{"Customer:public:password_hash"}}, &plan); err == nil {
		t.Fatal("exposed credentials")
	}
	if err = client.CallToolJSON(ctx, "forest_plan", blueprintInput{Base: catalog.ID, GraphQL: true, Read: []string{"Customer:admin:id,name"}}, &plan); err != nil {
		t.Fatal(err)
	}
	var p builder.Preview
	if err = client.CallToolJSON(ctx, "forest_plan_diff", blueprintRef{ID: plan.ID}, &p); err != nil || p.Statements != 0 || p.Readable != 1 || p.Writable != 0 {
		t.Fatal(err, p)
	}
}

func TestBlueprintCLI(t *testing.T) {
	t.Chdir(t.TempDir())
	db := bpFixture(t)
	t.Setenv("FOREST_PRODUCTION_URL", db)
	t.Setenv("FOREST_PRODUCTION_DIALECT", "sqlite")
	run := func(args ...string) string {
		cmd := newRootCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.ExecuteContext(t.Context()); err != nil {
			t.Fatalf("%q: %v: %s", args, err, out.String())
		}
		return out.String()
	}
	for _, args := range [][]string{{"schema", "inspect", "--database", "production"}, {"schema", "pull", "--database", "production"}, {"schema", "lint"}, {"schema", "diff", "--database", "production"}, {"blueprint", "export", "--json"}, {"plan", "show"}} {
		if s := run(args...); strings.Contains(s, "private-") || strings.Contains(s, db) {
			t.Error("unexpected private data")
		}
	}
	if s := run("schema", "visualize"); !strings.Contains(s, "Customer ||--o{ Order") {
		t.Fatal(s)
	}
	for _, kind := range []string{"api", "admin", "sdk", "policies", "events", "tests", "seed", "factories"} {
		var p builder.Preview
		s := run("generate", kind, "--rest", "--graphql", "--read", "Customer:admin:id,name", "--json")
		if err := json.Unmarshal([]byte(s), &p); err != nil || p.Statements != 0 || p.Readable != 1 || p.Writable != 0 {
			t.Fatal(err, s)
		}
	}
	if s := run("build", "status", "--json"); strings.Contains(s, "create") || strings.Contains(s, "update") {
		t.Fatal(s)
	}
}

func TestBlueprintWizardAndPermissions(t *testing.T) {
	t.Chdir(t.TempDir())
	cmd := newRootCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetIn(strings.NewReader("customers and orders\nsqlite\ny\ngraphql\ny\n"))
	cmd.SetArgs([]string{"plan"})
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err, out.String())
	}
	plan, err := builder.Load(".", builder.DefaultFile)
	if err != nil || plan == nil || plan.REST || !plan.GraphQL || plan.Models["Order"].Tenant != "tenant_id" {
		t.Fatal(err, plan)
	}
	if err = (&blueprintFlags{readAll: "public"}).options(plan); err == nil {
		t.Fatal("unsafe read-all")
	}
	if err = (&blueprintFlags{rest: true, readAll: "admin"}).options(plan); err != nil {
		t.Fatal(err)
	}
	if !plan.REST || !plan.GraphQL || !slices.Contains(plan.Models["Customer"].Policy.Fields, "email") || slices.Contains(plan.Models["Customer"].Policy.Fields, "tenant_id") {
		t.Fatal(plan)
	}
}

func TestBlueprintPlanSourceChanged(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	svc, err := (&cliServer{root: dir, profile: "blueprint", allowWrite: true}).server()
	if err != nil {
		t.Fatal(err)
	}
	client, err := mcp.NewTestClient(ctx, svc)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var result blueprintResult
	if err = client.CallToolJSON(ctx, "forest_plan", blueprintInput{Task: "build orders"}, &result); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "forest.yaml"), []byte("models: {Manual: {fields: {name: string}}}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var p builder.Preview
	if err = client.CallToolJSON(ctx, "forest_plan_diff", blueprintRef{ID: result.ID}, &p); err == nil {
		t.Fatal("cached proposal can overwrite newer plan")
	}
}
