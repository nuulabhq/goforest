package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/plugin/registry"
	"github.com/nuulabhq/goforest/plugin/scaffold"
)

func TestPluginSandboxPolicy(t *testing.T) {
	root := t.TempDir()
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "tcp://example.invalid:2376")
	for _, image := range []string{"golang:latest", "sha256:a", "sha256:" + strings.Repeat("F", 64)} {
		if _, err := openPluginSandbox(t.Context(), root, image); err == nil || !strings.Contains(err.Error(), "image ID") {
			t.Fatalf("expected invalid image ID, got %v", err)
		}
	}
	files, err := scaffold.Files(scaffold.Options{ID: "acme/check"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := registry.Pack(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := testPluginWithImage(t.Context(), b, "", "sha256:"+strings.Repeat("a", 64)); err == nil || !strings.Contains(err.Error(), "local Docker socket") {
		t.Fatalf("expected rejection before building or running tests: %v", err)
	}
}

// Opt in with the full ID of an already present, trusted Linux image.
func TestPluginSandboxDocker(t *testing.T) {
	image := os.Getenv("FOREST_PLUGIN_SANDBOX_IMAGE")
	if image == "" {
		t.Skip("requires local Docker and FOREST_PLUGIN_SANDBOX_IMAGE")
	}
	sdk, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	files, err := scaffold.Files(scaffold.Options{ID: "acme/check"})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FOREST_PLUGIN_SENTINEL", "private")
	files["sandbox_test.go"] = `package plugin
import ("os"; "strings"; "testing")
func TestContainer(t *testing.T) {
	if os.Getuid() != 65534 || os.Getgid() != 65534 { t.Fatal("unexpected user") }
	for _, key := range []string{"FOREST_PLUGIN_SENTINEL", "HTTP_PROXY", "https_proxy", "ALL_PROXY"} {
		if os.Getenv(key) != "" { t.Errorf("unexpected environment %s", key) }
	}
	if _, err := os.Stat("plugin.go"); err != nil { t.Fatal(err) }
	if _, err := os.Stat("/go.work"); !os.IsNotExist(err) { t.Fatal("unexpected workspace") }
	if err := os.WriteFile("unexpected", nil, 0600); err == nil { t.Fatal("source writable") }
	if err := os.WriteFile("/tmp/expected", nil, 0600); err != nil { t.Fatal(err) }
	data, err := os.ReadFile("/proc/self/status")
	if err != nil || !strings.Contains(string(data), "CapEff:\t0000000000000000") ||
		!strings.Contains(string(data), "NoNewPrivs:\t1") { t.Fatal("unexpected process privileges") }
	links, err := os.ReadDir("/sys/class/net")
	if err != nil || len(links) != 1 || links[0].Name() != "lo" { t.Fatal("unexpected network") }
}`
	b, err := registry.Pack(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := testPluginWithImage(t.Context(), b, sdk, image); err != nil {
		t.Fatal(err)
	}
	files["failure_test.go"] = `package plugin
import "testing"
func TestFailure(t *testing.T) { t.Fatal("fixture inside the sandbox") }`
	b, err = registry.Pack(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := testPluginWithImage(t.Context(), b, sdk, image); err == nil ||
		!strings.Contains(err.Error(), "sandboxed plugin tests failed") || !strings.Contains(err.Error(), "fixture inside the sandbox") {
		t.Fatalf("missing container test failure: %v", err)
	}
}
