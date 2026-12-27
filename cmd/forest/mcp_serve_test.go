package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/cmd/forest/internal/deploy"
	"github.com/nuulabhq/goforest/mcp"
)

type deployTransport func(*http.Request) (*http.Response, error)

func (f deployTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMCPPermissions(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []*cliServer{
		{root: root, allowDeploy: true},
		{root: root, readOnly: true, allowRun: true},
		{root: root, readOnly: true, allowDeploy: true, target: deploy.Target{Provider: "render", Service: "srv-test"}},
		{root: root, allowDeploy: true, target: deploy.Target{Provider: "betterstack", Service: "web", Namespace: "prod", Container: "app"}},
	} {
		if _, err := tc.server(); err == nil {
			t.Fatal("invalid server options accepted")
		}
	}
	for _, readonly := range []bool{true, false} {
		srv, err := (&cliServer{root: root, readOnly: readonly, allowWrite: !readonly}).server()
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
		var names []string
		for _, tool := range tools {
			names = append(names, tool.Name)
		}
		if slices.Contains(names, "forest_new") == readonly || !slices.Contains(names, "forest_deploy_plan") {
			t.Fatal(names)
		}
		for _, blocked := range []string{"forest_deploy_apply", "forest_test", "forest_commands", "forest_frontend", "forest_deploy_status"} {
			if slices.Contains(names, blocked) {
				t.Fatalf("unexpected tool %s", blocked)
			}
		}
		var plan deploy.Plan
		if err := tc.CallToolJSON(t.Context(), "forest_deploy_plan", map[string]any{"target": deploy.Target{Provider: "render", Service: "srv-fake"}, "revision": strings.Repeat("a", 40)}, &plan); err != nil || plan.Target.Service != "srv-fake" {
			t.Fatal(plan, err)
		}
	}
}

func TestMCPNoxidCompilerEnvironment(t *testing.T) {
	web := t.TempDir()
	if err := writeNewFiles(web, map[string]string{"src/App.nox": "component App {}"}); err != nil {
		t.Fatal(err)
	}
	compiler := filepath.Join(t.TempDir(), "compiler directory")
	t.Setenv("NOXID_BIN", filepath.Join(compiler, "noxid"))
	t.Setenv("NOXID_DIR", compiler)
	t.Setenv("NOXID_TOKEN", "private-value")
	check := func(dir, exe, action string, want bool) {
		t.Helper()
		env := localCommand(t.Context(), dir, "", exe, action).Env
		for _, key := range []string{"NOXID_BIN", "NOXID_DIR"} {
			if slices.Contains(env, key+"="+os.Getenv(key)) != want {
				t.Errorf("unexpected %s forwarding for %s %s", key, exe, action)
			}
		}
		if slices.Contains(env, "NOXID_TOKEN=private-value") {
			t.Fatal("forwarded a secret to a project")
		}
	}
	check(web, "pnpm", "build", true)
	check(web, "pnpm", "install", false)
	check(web, "go", "build", false)
	check(t.TempDir(), "pnpm", "build", false)
	t.Setenv("NOXID_BIN", "./noxid")
	t.Setenv("NOXID_DIR", "../noxid")
	check(web, "pnpm", "build", false)
}

func TestMCPDeployBoundTarget(t *testing.T) {
	t.Setenv("RENDER_API_KEY", "only-in-headers")
	calls := 0
	tr := deployTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Header.Get("Authorization") != "Bearer only-in-headers" || req.URL.Host != "api.render.com" {
			t.Error("wrong host or authentication")
		}
		response := `{"id":"dep-abc","status":"build_in_progress"}`
		if req.Method == "GET" {
			if req.URL.Path != "/v1/services/srv-pinned/deploys/dep-abc" {
				t.Error(req.URL.Path)
			}
			response = `{"id":"dep-abc","status":"live"}`
		} else if req.URL.Path != "/v1/services/srv-pinned/deploys" {
			t.Error(req.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(response))}, nil
	})
	s := cliServer{root: t.TempDir(), allowDeploy: true, approvedRevision: strings.Repeat("b", 40), target: deploy.Target{Provider: "render", Service: "srv-pinned"}, client: deploy.Client{HTTP: &http.Client{Transport: tr}}}
	srv, err := s.server()
	if err != nil {
		t.Fatal(err)
	}
	tc, err := mcp.NewTestClient(t.Context(), srv)
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	if err := os.WriteFile(filepath.Join(s.root, "go.mod"), []byte("module trails\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var preview, saved cliOutput
	if err := tc.CallToolJSON(t.Context(), "forest_deploy_workflow", workflowInput{Branch: "release/v1"}, &preview); err != nil {
		t.Fatal(err)
	}
	for _, in := range []initInput{{Branch: "main"}, {Project: "../other", Branch: "main", Confirm: true}, {Branch: "*", Confirm: true}} {
		if err := tc.CallToolJSON(t.Context(), "forest_deploy_init", in, &saved); err == nil {
			t.Fatal("accepted invalid workflow", in)
		}
	}
	workflow := initInput{Branch: "release/v1", Confirm: true}
	if err := tc.CallToolJSON(t.Context(), "forest_deploy_init", workflow, &saved); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(s.root, ".github/workflows/forest-render.yml"))
	if err != nil || string(data) != preview.Output || !strings.Contains(preview.Output, "srv-pinned") {
		t.Fatal("workflow differs from preview", err)
	}
	if err := tc.CallToolJSON(t.Context(), "forest_deploy_init", workflow, &saved); err == nil {
		t.Fatal("overwrote workflow")
	}
	sha := strings.Repeat("b", 40)
	var r deploy.Result
	for _, args := range []map[string]any{
		{"revision": sha, "confirm": false},
		{"revision": "main", "confirm": true},
		{"revision": strings.Repeat("a", 40), "confirm": true},
		{"revision": sha, "confirm": true, "service": "srv-other"},
	} {
		if err := tc.CallToolJSON(t.Context(), "forest_deploy_apply", args, &r); err == nil {
			t.Fatal("accepted", args)
		}
	}
	if calls != 0 {
		t.Fatal("invalid input was submitted")
	}
	if err := tc.CallToolJSON(t.Context(), "forest_deploy_apply", applyInput{Revision: sha, Confirm: true}, &r); err != nil || r.ID != "dep-abc" {
		t.Fatal(r, err)
	}
	if err := tc.CallToolJSON(t.Context(), "forest_deploy_apply", applyInput{Revision: sha, Confirm: true}, &r); err == nil {
		t.Fatal("approval reused")
	}
	if err := tc.CallToolJSON(t.Context(), "forest_deploy_status", statusInput{ID: r.ID}, &r); err != nil || r.State != "live" || calls != 2 {
		t.Fatal(r, err, calls)
	}
}

func TestMCPCloudPin(t *testing.T) {
	s := cliServer{root: t.TempDir(), allowDeploy: true, target: deploy.Target{Provider: "betterstack", Service: "api", Namespace: "prod", Container: "web"}, image: "ghcr.io/team/camp"}
	srv, err := s.server()
	if err != nil {
		t.Fatal(err)
	}
	tc, err := mcp.NewTestClient(t.Context(), srv)
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	var plan deploy.Plan
	for _, repo := range []string{s.image, s.image + "-other"} {
		ref := repo + "@sha256:" + strings.Repeat("b", 64)
		err := tc.CallToolJSON(t.Context(), "forest_deploy_plan", planInput{Revision: ref}, &plan)
		if (repo == s.image) != (err == nil) {
			t.Fatal(repo, err)
		}
	}
}

func TestForestCLIStdio(t *testing.T) {
	if testing.Short() {
		t.Skip("builds CLI and generated app")
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "forest.exe")
	if log, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatal(string(log), err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	client, err := mcp.Connect(ctx, mcp.ServerConfig{Name: "forest", Command: bin, Args: []string{"mcp", "serve", "--root", tmp, "--allow-write", "--allow-run", "--allow-database"}, Timeout: 2 * time.Minute, Env: map[string]string{"RENDER_API_KEY": "must-not-leak", "DATABASE_URL": filepath.Join(tmp, "chosen.db")}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	type args = map[string]any
	call := func(name string, in args, want string) {
		t.Helper()
		r, err := client.CallTool(ctx, "forest_"+name, in)
		if err != nil || r.IsError || !strings.Contains(string(r.JSON()), want) || strings.Contains(string(r.JSON()), "must-not-leak") {
			t.Fatalf("%s: %+v %v", name, r, err)
		}
	}
	reject := func(name string, in args) {
		t.Helper()
		r, err := client.CallTool(ctx, "forest_"+name, in)
		if err == nil && !r.IsError {
			t.Fatalf("allowed %s %+v", name, in)
		}
	}
	reject("new", args{"name": "../escape"})
	reject("info", args{"project": "../escape"})
	reject("new", args{"name": "--help"})
	reject("new", args{"name": "wrong", "frontend": "noxid --verify"})
	call("new", args{"name": "timber", "frontend": "noxid"}, "Created Forest")
	call("context", args{"project": "timber"}, "web/src/App.nox")
	call("new", args{"name": "camp", "module": "example.org/camp", "docker": true, "auth": "api-key", "database": "sqlite", "frontend": "html"}, "Created Forest")
	reject("new", args{"name": "camp"})
	project := args{"project": "camp"}
	dir := filepath.Join(tmp, "camp")
	checkStarterFile(t, filepath.Join(dir, "Dockerfile"), "FROM")
	call("generate", args{"project": "camp", "kind": "module", "name": "permits"}, "REGISTER main.go")
	call("generate", args{"project": "camp", "kind": "service", "name": "cabins"}, "cabins_service.go")
	cabins := args{"project": "camp", "kind": "module", "name": "cabins"}
	service := filepath.Join(dir, "modules", "cabins", "cabins_service.go")
	custom := strings.Replace(serviceTemplate("cabins", "Cabins"), "return []string{}", `return []string{"Spruce"}`, 1)
	if err := os.WriteFile(service, []byte(custom), 0644); err != nil {
		t.Fatal(err)
	}
	call("generate_plan", cabins, "reused_service")
	call("generate", cabins, "REUSE ")
	reject("generate", cabins)
	if got, err := os.ReadFile(service); err != nil || string(got) != custom {
		t.Fatal("MCP changed the existing service", err)
	}
	call("generate", args{"project": "camp", "kind": "command", "name": "report"}, "command_report_cmd.go")
	call("info", project, "example.org/camp")
	call("routes", project, "permits_controller.go")
	call("deploy_workflow", args{"target": args{"provider": "render", "service": "srv-abc"}}, "FOREST_CLI_VERSION")
	reject("database", args{"project": "camp", "action": "up"})
	reject("database", args{"project": "camp", "action": "rollback", "confirm": true})
	outside := t.TempDir()
	if os.Symlink(outside, filepath.Join(tmp, "other")) == nil {
		reject("new", args{"name": "other"})
		reject("generate", args{"project": "other", "kind": "module", "name": "outside"})
		if err := os.Symlink(outside, filepath.Join(dir, "modules", "escape")); err != nil {
			t.Fatal(err)
		}
		reject("generate", args{"project": "camp", "kind": "module", "name": "escape"})
		entries, _ := os.ReadDir(outside)
		if len(entries) != 0 {
			t.Fatal("wrote outside workspace")
		}
	}
	// Use the local source to exercise the current framework without requiring a new release.
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	edit := exec.Command("go", "mod", "edit", "-replace=github.com/nuulabhq/goforest="+root)
	edit.Dir = dir
	if out, err := edit.CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	if err := os.WriteFile(filepath.Join(dir, "env_test.go"), []byte(`package main
import ("os";"testing")
func TestProcessEnvironment(t *testing.T) {if os.Getenv("DATABASE_URL")!=""||os.Getenv("RENDER_API_KEY")!=""{t.Fatal("deployment credentials passed to project")}}
`), 0644); err != nil {
		t.Fatal(err)
	}
	order := args{"project": "camp", "kind": "resource", "name": "Order", "tenant": true, "pagination": true, "validation": true, "tests": true}
	reject("generate_plan", args{"project": "camp", "kind": "module", "name": "Order", "tenant": true})
	call("generate_plan", order, "order_resource_test.go")
	call("generate", order, "order.WithTenant")
	for _, expected := range []string{"forest.TenantResource", "forest.Paginate", "required,max=120"} {
		checkStarterFile(t, filepath.Join(dir, "modules/order/order_resource.go"), expected)
	}
	checkStarterFile(t, filepath.Join(dir, "modules/order/order_resource_test.go"), "foresttest.TestResource")
	reject("generate", order)
	call("tidy", project, "output")
	call("build", project, "output")
	call("test", args{"project": "camp", "race": false}, "example.org/camp")
	call("test", args{"project": "camp", "race": false, "cover": true}, "total: (statements)")
	call("commands", args{"project": "camp", "name": "report", "args": []string{"--name", "Cedar"}}, "report: Cedar")
	call("database", args{"project": "camp", "action": "up", "confirm": true}, "output")
	call("database", args{"project": "camp", "action": "seed", "confirm": true}, "output")
	if _, err := os.Stat(filepath.Join(tmp, "chosen.db")); err != nil {
		t.Fatal(err)
	}
}
