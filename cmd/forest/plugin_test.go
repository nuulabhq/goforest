package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/plugin/manifest"
	"github.com/nuulabhq/goforest/plugin/registry"
	"github.com/nuulabhq/goforest/plugin/scaffold"
)

func pluginCLI(t *testing.T, ok bool, stdin string, args ...string) []byte {
	t.Helper()
	cmd := newRootCmd()
	cmd.SetArgs(append([]string{"plugin", "--json"}, args...))
	cmd.SetIn(strings.NewReader(stdin))
	var out, stderr bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	err := cmd.Execute()
	if (err == nil) != ok || ok && !json.Valid(out.Bytes()) {
		t.Fatalf("plugin %q: %v, %s %s", args, err, stderr.String(), out.String())
	}
	return out.Bytes()
}

func pluginTarget(t *testing.T, dir string) {
	t.Helper()
	err := writeStarter(dir, map[string]string{
		"go.mod":  "module example.com/hike\n\ngo 1.26.0\n\nrequire github.com/nuulabhq/goforest v0.8.0\nreplace github.com/nuulabhq/goforest => ../forest\n",
		"main.go": "package main\nimport \"github.com/nuulabhq/goforest\"\nfunc main(){_=forest.New(nil)}\n",
	}, true)
	if err != nil {
		t.Fatal(err)
	}
}
func TestPluginLifecycle(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	pluginCLI(t, true, "", "new", "acme/tours", "--features", "sdk,ai,mcp,graphql", "--dry-run")
	if entries, _ := os.ReadDir("."); len(entries) != 0 {
		t.Fatal("preview wrote to disk")
	}
	pluginCLI(t, true, "", "new", "acme/tours", "--features", "sdk,ai,mcp,graphql")
	pluginCLI(t, false, "", "new", "acme/tours")
	pluginCLI(t, true, "", "doctor", "tours")
	pluginCLI(t, true, "", "publish", "tours", "--registry", "reg")
	pluginCLI(t, true, "", "inspect", "acme/tours", "--registry", "reg", "--source")
	pluginTarget(t, "app")
	t.Chdir("app")
	do := func(op string, extra ...string) []string {
		return append([]string{op, "acme/tours", "--registry", "../reg"}, extra...)
	}
	var p pluginPlan
	if err := json.Unmarshal(pluginCLI(t, true, "", do("add", "--dry-run")...), &p); err != nil || p.Applied || len(p.MigrationSQL) == 0 || len(p.Digest) != 64 {
		t.Fatal(err, p)
	}
	pluginCLI(t, false, "", do("add")...)
	pluginCLI(t, false, "", do("add", "--sha256", strings.Repeat("f", 64))...)
	pluginCLI(t, false, "", do("add", "--digest", strings.Repeat("e", 64))...)
	if _, err := os.Stat(pluginBase); !os.IsNotExist(err) {
		t.Fatal("dry run or failed check changed project")
	}
	pluginCLI(t, true, "", do("add", "--digest", p.Digest)...)
	pluginCLI(t, true, "", "doctor")
	checkStarterFile(t, "main.go", "forestplugins.Module()")
	checkStarterFile(t, pluginIndex, "internal/forestplugins/acme/tours")
	pluginCLI(t, false, "", do("update", "--dry-run")...)
	pluginCLI(t, false, "", "add", "acme/tours", "--from", "../tours", "--dry-run")
	path := "../tours/" + manifest.Filename
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, bytes.Replace(data, []byte("v0.1.0"), []byte("v0.1.1"), 1), 0644); err != nil {
		t.Fatal(err)
	}
	pluginCLI(t, false, "", "doctor", "../tours")
	pluginCLI(t, true, "", "sync", "../tours", "--dry-run")
	pluginCLI(t, false, "", "doctor", "../tours")
	pluginCLI(t, true, "", "sync", "../tours")
	pluginCLI(t, true, "", "publish", "../tours", "--registry", "../reg")
	if err = json.Unmarshal(pluginCLI(t, true, "", do("update", "--dry-run")...), &p); err != nil || p.Entry.Version != "v0.1.1" {
		t.Fatal(err, p)
	}
	pluginCLI(t, true, "", do("update", "--sha256", p.Entry.SHA256)...)
	pluginCLI(t, true, "", "add", "forest/greeting")
	pluginCLI(t, true, "", "remove", "acme/tours")
	pluginCLI(t, true, "", "list")
	if _, err = os.Stat(pluginBase + "/acme/tours/plugin.go"); !os.IsNotExist(err) {
		t.Fatal("removal left active plugin code")
	}
	changed := pluginBase + "/forest/greeting/plugin.go"
	if err = os.WriteFile(changed, []byte("package plugin"), 0644); err != nil {
		t.Fatal(err)
	}
	pluginCLI(t, false, "", "remove", "forest/greeting")
	pluginCLI(t, false, "", "doctor")
	checkStarterFile(t, changed, "package plugin")
}
func TestPluginWizardAndBoundaries(t *testing.T) {
	t.Chdir(t.TempDir())
	pluginCLI(t, true, "bad\nacme/test\n"+strings.Repeat("n\n", 10), "new")
	pluginCLI(t, true, "", "doctor", "test")
	pluginCLI(t, false, "", "new", "../evil", "--dir", "bad")
	pluginCLI(t, false, "", "new", "acme/more", "--features", "unknown")
	pluginCLI(t, false, "", "new", "acme/../more")
	pluginTarget(t, "host")
	t.Chdir("host")
	pluginCLI(t, true, "", "add", "forest/greeting", "--manual")
	if _, err := os.Stat(pluginIndex); !os.IsNotExist(err) {
		t.Fatal("manual registration created auto imports")
	}
	pluginCLI(t, true, "", "remove", "forest/greeting")
	pluginCLI(t, true, "", "list")
	if err := os.WriteFile(pluginBase+"/unmanaged.go", []byte("package forestplugins"), 0644); err != nil {
		t.Fatal(err)
	}
	pluginCLI(t, false, "", "add", "forest/dispatch")
}
func TestPluginMCP(t *testing.T) {
	root := t.TempDir()
	pluginTarget(t, filepath.Join(root, "app"))
	for _, write := range []bool{false, true} {
		s, err := (&cliServer{root: root, allowWrite: write}).server()
		if err != nil {
			t.Fatal(err)
		}
		tc, err := mcp.NewTestClient(t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		defer tc.Close()
		tools, err := tc.ListTools(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, v := range tools {
			names = append(names, v.Name)
		}
		if slices.Contains(names, "forest_plugin_apply") != write {
			t.Fatalf("wrong tools %v", names)
		}
		var result pluginMatches
		if err = tc.CallToolJSON(t.Context(), "forest_plugin_search", map[string]any{"query": "greeting"}, &result); err != nil || len(result.Entries) == 0 {
			t.Fatal(result, err)
		}
		var data map[string]any
		if err = tc.CallToolJSON(t.Context(), "forest_plugin_inspect", map[string]any{"ref": "forest/greeting"}, &data); err != nil || data["manifest"] == nil {
			t.Fatal(err, data)
		}
		req := map[string]any{"operation": "add", "project": "app", "ref": "forest/greeting"}
		var plan pluginPlan
		if err = tc.CallToolJSON(t.Context(), "forest_plugin_plan", req, &plan); err != nil || len(plan.Digest) != 64 || plan.Applied {
			t.Fatal(err, plan)
		}
		if err = tc.CallToolJSON(t.Context(), "forest_plugin_new", map[string]any{"id": "acme/field", "write": true}, &data); (err == nil) != write {
			t.Fatal("write gating", err)
		}
		if err = tc.CallToolJSON(t.Context(), "forest_plugin_new", map[string]any{"id": "acme/../../escape", "write": true}, &data); err == nil {
			t.Fatal("accepted unsafe directory")
		}
		if !write {
			continue
		}
		if err = tc.CallToolJSON(t.Context(), "forest_plugin_apply", req, &plan); err == nil {
			t.Fatal("applied without reviewed digest")
		}
		var out pluginPlan
		req["digest"] = plan.Digest
		if err = tc.CallToolJSON(t.Context(), "forest_plugin_apply", req, &out); err != nil || !out.Applied {
			t.Fatal(err, out)
		}
		if err = tc.CallToolJSON(t.Context(), "forest_plugin_doctor", map[string]any{"project": "app"}, &data); err != nil || data["ok"] != true {
			t.Fatal(err, data)
		}
	}
}
func TestPluginExternalTrust(t *testing.T) {
	dir := t.TempDir()
	pluginTarget(t, filepath.Join(dir, "app"))
	files, err := scaffold.Files(scaffold.Options{ID: "acme/book"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := registry.Pack(files)
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "reg")
	if _, err = registry.Publish(source, b); err != nil {
		t.Fatal(err)
	}
	for _, trusted := range []bool{false, true} {
		c := &cliServer{root: dir, allowWrite: true, pluginRegistry: source}
		if trusted {
			c.pluginTrust = filepath.Join(dir, "pins.json")
			data, _ := json.Marshal(registry.Trust{"acme/book@v0.1.0": b.SHA256})
			if err = os.WriteFile(c.pluginTrust, data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		s, err := c.server()
		if err != nil {
			t.Fatal(err)
		}
		tc, err := mcp.NewTestClient(t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		defer tc.Close()
		req := map[string]any{"operation": "add", "ref": "acme/book", "project": "app"}
		var plan pluginPlan
		if err = tc.CallToolJSON(t.Context(), "forest_plugin_plan", req, &plan); err != nil {
			t.Fatal(err)
		}
		req["digest"] = plan.Digest
		if trusted {
			if err = os.WriteFile(c.pluginTrust, []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			if err = tc.CallToolJSON(t.Context(), "forest_plugin_apply", req, &plan); err == nil {
				t.Fatal("respected revoked trust pin")
			}
			writeSecurityPins(t, b, c.pluginTrust)
		}
		if err = tc.CallToolJSON(t.Context(), "forest_plugin_apply", req, &plan); (err == nil) != trusted {
			t.Fatal(err, trusted)
		}
	}
}

func TestPluginRejectsOldReleaseAndCrossProjectDigest(t *testing.T) {
	checkout, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	t.Chdir(root)
	for _, dir := range []string{"app1", "app2"} {
		pluginTarget(t, dir)
		data, err := os.ReadFile(dir + "/go.mod")
		if err != nil {
			t.Fatal(err)
		}
		old := bytes.Replace(bytes.Split(data, []byte("replace "))[0], []byte("v0.8.0"), []byte("v0.7.0"), 1)
		if err = os.WriteFile(dir+"/go.mod", old, 0644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir("app1")
	pluginCLI(t, false, "", "add", "forest/greeting")
	if _, err := os.Stat(pluginLockFile); !os.IsNotExist(err) {
		t.Fatal("incompatible app modified")
	}
	var plan pluginPlan
	args := []string{"add", "forest/greeting", "--forest-dir", checkout}
	if err = json.Unmarshal(pluginCLI(t, true, "", append(args, "--dry-run")...), &plan); err != nil || !slices.Contains(plan.Changes, "update go.mod") {
		t.Fatal(err, plan.Changes)
	}
	t.Chdir("../app2")
	pluginCLI(t, false, "", append(args, "--digest", plan.Digest)...)
	t.Chdir("../app1")
	pluginCLI(t, true, "", append(args, "--digest", plan.Digest)...)
	checkStarterFile(t, "go.mod", "replace "+frameworkPath)
	checkStarterFile(t, "go.mod", "require "+frameworkPath+" v0.8.0")
	pluginCLI(t, true, "", "doctor")
}

func TestPluginSyncPreservesUserFiles(t *testing.T) {
	t.Chdir(t.TempDir())
	pluginCLI(t, true, "", "new", "acme/visit")
	t.Chdir("visit")
	if err := os.WriteFile("sdk/actions.ts", []byte("export const custom = true"), 0644); err != nil {
		t.Fatal(err)
	}
	pluginCLI(t, false, "", "sync")
	checkStarterFile(t, "sdk/actions.ts", "custom = true")
	r, err := diagnose(t.Context(), ".", doctorOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range r.Diagnostics {
		if d.Code == "plugin.contract" {
			return
		}
	}
	t.Fatal("doctor did not flag the unrecognized artifact")
}
