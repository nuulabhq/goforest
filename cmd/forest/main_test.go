package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestScaffoldAndGenerators(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "timber-api")
	if err := scaffoldApp(dir, "example.com/timber-api"); err != nil {
		t.Fatalf("scaffoldApp: %v", err)
	}
	for _, rel := range []string{"go.mod", "main.go", ".env.example", "modules/greeting/greeting.go"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Fatalf("expected generated file %s: %v", rel, err)
		}
	}

	modDir := filepath.Join(dir, "modules")
	for _, tc := range []struct {
		kind string
		name string
	}{
		{"module", "billing"},
		{"entity", "product"},
		{"resolver", "catalog"},
		{"microservice", "billing"},
		{"guard", "tenant"},
		{"interceptor", "timing"},
		{"job", "invoice"},
		{"workflow", "onboarding"},
	} {
		files, err := generateResource(modDir, tc.kind, tc.name)
		if err != nil {
			t.Fatalf("generateResource(%s, %s): %v", tc.kind, tc.name, err)
		}
		if len(files) == 0 {
			t.Fatalf("expected files for %s %s", tc.kind, tc.name)
		}
	}
}
