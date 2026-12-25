package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/nuulabhq/goforest/version"
)

func TestScaffoldAndGenerators(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "timber-api")
	if err := runStarter(t, "", dir, "--module", "example.com/timber-api"); err != nil {
		t.Fatalf("scaffoldApp: %v", err)
	}
	for _, rel := range []string{"go.mod", "main.go", ".env.example", "modules/greeting/greeting.go"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Fatalf("expected generated file %s: %v", rel, err)
		}
	}
	mod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("module example.com/timber-api\n\ngo 1.26.0\n\nrequire github.com/nuulabhq/goforest v%s\n", version.Release)
	if string(mod) != want {
		t.Fatalf("generated go.mod = %q, want %q", mod, want)
	}

	modDir := filepath.Join(dir, "modules")
	for _, tc := range []struct {
		kind string
		name string
	}{
		{"module", "billing"},
		{"service", "orders"},
		{"controller", "orders"},
		{"entity", "product"},
		{"resolver", "catalog"},
		{"microservice", "billing"},
		{"guard", "tenant"},
		{"interceptor", "timing"},
		{"job", "invoice"},
		{"workflow", "onboarding"},
	} {
		plan, err := generateResource(modDir, tc.kind, tc.name, resourceOptions{})
		if err != nil {
			t.Fatalf("generateResource(%s, %s): %v", tc.kind, tc.name, err)
		}
		if len(plan.Files) == 0 {
			t.Fatalf("expected files for %s %s", tc.kind, tc.name)
		}
	}

	if testing.Short() {
		return
	}
	// Verify all ten generators against the actual APIs in this checkout.
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"mod", "edit", "-replace=github.com/nuulabhq/goforest=" + root},
		{"build", "-mod=mod", "./..."},
	} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %v: %v\n%s", args, err, out)
		}
	}
}
