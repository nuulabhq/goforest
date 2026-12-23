package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpsCLIRoutesInfoAndDevFingerprint(t *testing.T) {
	// 1. scanProjectRoutes discovers routes via Go AST
	dir := t.TempDir()
	ctrlSrc := `package demo
import "github.com/nuulabhq/goforest"
type DemoCtrl struct{}
func (DemoCtrl) Routes(r *forest.Router) {
	r.GET("/users", nil)
	r.POST("/users", nil)
	r.DELETE("/users/:id", nil)
}
`
	if err := os.WriteFile(filepath.Join(dir, "demo_controller.go"), []byte(ctrlSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	routes, err := scanProjectRoutes(dir)
	if err != nil || len(routes) != 3 {
		t.Fatalf("expected 3 discovered routes, got %+v err=%v", routes, err)
	}

	// Execute `forest routes -d <dir>` command
	cmd := newRootCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"routes", "-d", dir})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("forest routes failed: %v", err)
	}
	if !strings.Contains(buf.String(), "DELETE") || !strings.Contains(buf.String(), "/users/:id") {
		t.Fatalf("unexpected routes output:\n%s", buf.String())
	}

	// 2. `forest info` outputs runtime & module metadata
	buf.Reset()
	infoCmd := newRootCmd()
	infoCmd.SetOut(&buf)
	infoCmd.SetArgs([]string{"info"})
	if err := infoCmd.Execute(); err != nil {
		t.Fatalf("forest info failed: %v", err)
	}
	if !strings.Contains(buf.String(), "Forest Framework Info") {
		t.Fatalf("unexpected info output:\n%s", buf.String())
	}

	// 3. scanTreeFingerprint detects edits cleanly
	exts := map[string]bool{".go": true}
	h1, err := scanTreeFingerprint(dir, exts)
	if err != nil || h1 == "" {
		t.Fatalf("fingerprint 1 failed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "demo_controller.go"), []byte(ctrlSrc+"\n// edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h2, err := scanTreeFingerprint(dir, exts)
	if err != nil || h1 == h2 {
		t.Fatalf("expected fingerprint to change after edit (%s vs %s)", h1, h2)
	}
}
