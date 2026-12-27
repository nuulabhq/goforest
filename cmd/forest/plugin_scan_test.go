package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/plugin/registry"
	"github.com/nuulabhq/goforest/plugin/scaffold"
	"github.com/nuulabhq/goforest/plugin/security"
)

func securityFixture(t *testing.T, dir, version, extra string) registry.Bundle {
	t.Helper()
	files, err := scaffold.Files(scaffold.Options{ID: "acme/field", Version: version, Features: []string{"sdk", "mcp", "ai", "graphql"}})
	if err != nil {
		t.Fatal(err)
	}
	files["extra.go"] = "package plugin\n" + extra
	if err = writeStarter(dir, files, true); err != nil {
		t.Fatal(err)
	}
	b, err := registry.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func writeSecurityPins(t *testing.T, b registry.Bundle, path string) {
	t.Helper()
	data, _ := json.Marshal(registry.Trust{b.Manifest.ID + "@" + b.Manifest.Version: b.SHA256})
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}
func TestPluginSecurityGates(t *testing.T) {
	t.Chdir(t.TempDir())
	valid := securityFixture(t, "ok", "v0.1.0", "")
	blocked := securityFixture(t, "blocked", "v0.2.0", "//go:generate never-execute\n")
	writeSecurityPins(t, blocked, "pins.json")
	var report pluginScan
	if err := json.Unmarshal(pluginCLI(t, false, "", "scan", "--from", "blocked"), &report); err != nil || report.Status != security.Block || report.SHA256 != blocked.SHA256 {
		t.Fatal(err, report)
	}
	pluginCLI(t, true, "", "inspect", "--from", "blocked")
	pluginCLI(t, false, "", "test", "blocked", "--sha256", blocked.SHA256)
	pluginCLI(t, false, "", "publish", "blocked", "--registry", "reg", "--sha256", blocked.SHA256)
	pluginCLI(t, false, "", "doctor", "blocked")
	pluginTarget(t, "app")
	t.Chdir("app")
	pluginCLI(t, false, "", "add", "--from", "../blocked", "--trust", "../pins.json", "--manual")
	pluginCLI(t, false, "", "add", "--from", "../ok", "--trust", "../pins.json", "--sha256", valid.SHA256)
	if data := pluginCLI(t, false, "", "scan", "--from", "../ok", "--trust", "../pins.json", "--advisories"); !bytes.Contains(data, []byte("trust.mismatch")) || bytes.Contains(data, []byte("advisories_checked")) {
		t.Fatal(string(data))
	}
	pluginCLI(t, true, "", "add", "--from", "../ok", "--sha256", valid.SHA256)
	before, _ := os.ReadFile(pluginLockFile)
	pluginCLI(t, false, "", "update", "--from", "../blocked", "--trust", "../pins.json")
	after, _ := os.ReadFile(pluginLockFile)
	if !bytes.Equal(before, after) {
		t.Fatal("blocked upgrade changed lock")
	}
	pluginCLI(t, true, "", "scan", "--installed", "--strict")
	pluginCLI(t, true, "", "doctor")
}
func TestPluginExternalReviewAndRevocation(t *testing.T) {
	t.Chdir(t.TempDir())
	b := securityFixture(t, "outside", "v0.1.0", "import \"os\"\nfunc readSetting()string{return os.Getenv(\"SETTING\")}\n")
	data := pluginCLI(t, true, "", "scan", "--from", "outside")
	if !bytes.Contains(data, []byte("go.environment")) {
		t.Fatal(string(data))
	}
	pluginCLI(t, false, "", "scan", "--from", "outside", "--strict")
	pluginCLI(t, false, "", "publish", "outside", "--registry", "catalog")
	pluginCLI(t, true, "", "publish", "outside", "--registry", "catalog", "--sha256", b.SHA256)
	writeSecurityPins(t, b, "pins.json")
	pluginTarget(t, "app")
	t.Chdir("app")
	pluginCLI(t, false, "", "add", "acme/field", "--registry", "../catalog", "--sha256", b.SHA256)
	pluginCLI(t, true, "", "add", "acme/field", "--registry", "../catalog", "--trust", "../pins.json")
	check := []string{"scan", "--installed", "--registry", "../catalog", "--trust", "../pins.json"}
	pluginCLI(t, true, "", check...)
	if err := os.WriteFile("../pins.json", []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	pluginCLI(t, false, "", check...)
	writeSecurityPins(t, b, "../pins.json")
	// Simulate an older release and a locally modified lock. Comparing both
	// local hashes alone would incorrectly certify this source.
	var lock pluginLock
	raw, _ := os.ReadFile(pluginLockFile)
	if err := json.Unmarshal(raw, &lock); err != nil {
		t.Fatal(err)
	}
	replace := func(extra string) {
		dir := pluginBase + "/acme/field"
		if err := os.WriteFile(dir+"/extra.go", []byte("package plugin\n"+extra), 0600); err != nil {
			t.Fatal(err)
		}
		local, err := registry.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		entry := lock.Plugins[b.Manifest.ID]
		entry.InstalledSHA256 = local.SHA256
		lock.Plugins[b.Manifest.ID] = entry
		raw, _ = json.Marshal(lock)
		if err = os.WriteFile(pluginLockFile, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	replace("// changed\n")
	pluginCLI(t, false, "", check...)
	replace("//go:generate never-execute\n")
	pluginCLI(t, false, "", "doctor")
	pluginCLI(t, false, "", "scan", "--installed")
	if err := checkManagedPlugins("."); err == nil || !strings.Contains(err.Error(), "go.directive") {
		t.Fatal(err)
	}
	pluginCLI(t, true, "", "list")
	pluginCLI(t, true, "", "remove", "acme/field")
	if err := checkManagedPlugins("."); err != nil {
		t.Fatal(err)
	}
}
func TestPluginScanMCPAndPackages(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	b := securityFixture(t, "demo", "v0.1.0", "//go:generate never-execute\n")
	if err := writeStarter("external", map[string]string{"package.json": `{"scripts":{"preinstall":"never-execute"}}`}, true); err != nil {
		t.Fatal(err)
	}
	cmd := newRootCmd()
	cmd.SetArgs([]string{"package", "scan", "external", "--json"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	if cmd.Execute() == nil || !json.Valid(out.Bytes()) || !strings.Contains(out.String(), "npm.lifecycle") {
		t.Fatal(out.String())
	}
	// A pinned, syntactically valid external release may still be blocked.
	pluginTarget(t, "app")
	writeSecurityPins(t, b, "pins.json")
	raw, _ := json.Marshal(struct {
		Schema int               `json:"schema_version"`
		Files  map[string]string `json:"files"`
	}{1, b.Files})
	index, _ := json.Marshal(registry.Index{SchemaVersion: 1, Entries: []registry.Entry{b.Entry("community")}})
	if err := writeStarter("catalog", map[string]string{"index.json": string(index), b.SHA256 + ".json": string(raw)}, true); err != nil {
		t.Fatal(err)
	}
	for _, write := range []bool{false, true} {
		c := &cliServer{root: dir, allowWrite: write, pluginTrust: filepath.Join(dir, "pins.json"), pluginRegistry: filepath.Join(dir, "catalog")}
		s, err := c.server()
		if err != nil {
			t.Fatal(err)
		}
		tc, err := mcp.NewTestClient(t.Context(), s)
		if err != nil {
			t.Fatal(err)
		}
		defer tc.Close()
		for _, req := range []map[string]any{{"ref": "acme/field"}, {"project": "demo"}} {
			var scan pluginScan
			if err := tc.CallToolJSON(t.Context(), "forest_plugin_scan", req, &scan); err != nil || scan.Status != security.Block {
				t.Fatal(err, scan)
			}
		}
		var report security.Report
		if err := tc.CallToolJSON(t.Context(), "forest_package_scan", map[string]any{"project": "external"}, &report); err != nil || report.Status != security.Block {
			t.Fatal(err, report)
		}
		if err := tc.CallToolJSON(t.Context(), "forest_package_scan", map[string]any{"project": "../external"}, &report); err == nil {
			t.Fatal("scanned outside workspace")
		}
		req := map[string]any{"ref": "acme/field", "project": "app", "operation": "add"}
		var plan pluginPlan
		if err := tc.CallToolJSON(t.Context(), "forest_plugin_plan", req, &plan); err == nil || !strings.Contains(err.Error(), "go.directive") {
			t.Fatal("plan", err)
		}
		if write {
			req["digest"] = strings.Repeat("0", 64)
			if err := tc.CallToolJSON(t.Context(), "forest_plugin_apply", req, &plan); err == nil || !strings.Contains(err.Error(), "go.directive") {
				t.Fatal("apply", err)
			}
		}
	}
}

func TestPackageSourcePin(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) (security.Report, error) {
		cmd := newRootCmd()
		cmd.SetArgs(append([]string{"package", "scan", dir, "--strict", "--json"}, args...))
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&bytes.Buffer{})
		err := cmd.Execute()
		var report security.Report
		if e := json.Unmarshal(out.Bytes(), &report); e != nil {
			t.Fatal(e, out.String())
		}
		return report, err
	}
	name := filepath.Join(dir, "index.js")
	if err := os.WriteFile(name, []byte("export const ok = true"), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := run()
	if err != nil || !validPluginHash(r.SourceSHA256) {
		t.Fatal(r, err)
	}
	if _, err := run("--sha256", r.SourceSHA256); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte("export const ok = false"), 0600); err != nil {
		t.Fatal(err)
	}
	r, err = run("--sha256", r.SourceSHA256)
	if err == nil || r.Status != security.Block || r.Findings[0].Code != "trust.mismatch" {
		t.Fatal(r, err)
	}
}

func TestPluginTrustFileRejectsAmbiguity(t *testing.T) {
	pluginCLI(t, false, "", "scan", "forest/greeting", "--trust", "")
	pluginCLI(t, false, "", "scan", "forest/greeting", "--registry", "")
	name := filepath.Join(t.TempDir(), "pins.json")
	entry := `"acme/field@v0.1.0":"` + strings.Repeat("1", 64) + `"`
	for _, data := range []string{"null", "[]", "{}{}", "{" + entry + "," + entry + "}", "{" + entry} {
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readPluginTrust(name); err == nil {
			t.Fatal("ambiguous trust policy accepted")
		}
	}
}
