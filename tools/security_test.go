package tools_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/tools"
)

func TestFileToolkit_PrefixAndSymlinkBypass(t *testing.T) {
	base := t.TempDir()
	allowed := filepath.Join(base, "data")
	sibling := filepath.Join(base, "data_secret")
	if err := os.MkdirAll(allowed, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sibling, 0755); err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(sibling, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("top-secret"), 0644); err != nil {
		t.Fatal(err)
	}

	// Symlink inside allowed dir pointing outside
	escapeLink := filepath.Join(allowed, "escape")
	if err := os.Symlink(sibling, escapeLink); err != nil {
		t.Skipf("symlinks unsupported on this filesystem: %v", err)
	}

	reg := tools.NewRegistry()
	tools.FileToolkit(allowed).RegisterTo(reg)

	// Sibling prefix bypass attempt
	in1, _ := json.Marshal(map[string]string{"path": secretFile})
	if _, err := reg.Execute(context.Background(), "read_file", string(in1)); err == nil {
		t.Fatal("expected sibling prefix bypass to be blocked")
	}

	// Symlink read escape attempt
	in2, _ := json.Marshal(map[string]string{"path": filepath.Join(escapeLink, "secret.txt")})
	if _, err := reg.Execute(context.Background(), "read_file", string(in2)); err == nil {
		t.Fatal("expected symlink read escape to be blocked")
	}

	// Symlink write escape attempt for non-existent file inside symlinked dir
	in3, _ := json.Marshal(map[string]string{"path": filepath.Join(escapeLink, "pwn.txt"), "content": "x"})
	if _, err := reg.Execute(context.Background(), "write_file", string(in3)); err == nil {
		t.Fatal("expected symlink write escape to be blocked")
	}

	// Legitimate read inside allowed dir should succeed
	okFile := filepath.Join(allowed, "ok.txt")
	if err := os.WriteFile(okFile, []byte("hello"), 0644); err != nil {
		t.Fatal(err)
	}
	in4, _ := json.Marshal(map[string]string{"path": okFile})
	out, err := reg.Execute(context.Background(), "read_file", string(in4))
	if err != nil || out != "hello" {
		t.Fatalf("expected legitimate read to succeed, got out=%q err=%v", out, err)
	}
}

func TestShellToolkit_BlockedCommandBypass(t *testing.T) {
	reg := tools.NewRegistry()
	tools.ShellToolkit(tools.DefaultShellConfig()).RegisterTo(reg)

	blockedCases := []string{
		`{"command": "rm -rf /tmp/nonexistent"}`,
		`{"command": "/bin/rm -rf /tmp/nonexistent"}`,
		`{"command": "./rm -f foo"}`,
		`{"command": "sh -c 'rm -rf /tmp/nonexistent'"}`,
		`{"command": "env rm -rf /tmp/nonexistent"}`,
	}

	for _, tc := range blockedCases {
		if _, err := reg.Execute(context.Background(), "run_command", tc); err == nil {
			t.Fatalf("expected command %s to be blocked", tc)
		}
	}

	// Quoted arguments should work cleanly
	out, err := reg.Execute(context.Background(), "run_command", `{"command": "echo \"hello world\""}`)
	if err != nil {
		t.Fatalf("expected quoted echo to succeed, got err=%v", err)
	}
	if !strings.Contains(out, "hello world") {
		t.Fatalf("expected output to contain 'hello world', got %s", out)
	}
}

func TestShellEnvIsAllowListed(t *testing.T) {
	t.Setenv("FOREST_TEST_SECRET_DSN", "postgres://u:p@h/db")
	tk := tools.ShellToolkit(tools.DefaultShellConfig())
	var run, getEnv *tools.Tool
	for _, tl := range tk.Tools {
		switch tl.Name {
		case "run_command":
			run = tl
		case "get_env":
			getEnv = tl
		}
	}
	out, err := run.Execute(context.Background(), `{"command":"env"}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "FOREST_TEST_SECRET_DSN") || !strings.Contains(out, "PATH=") {
		t.Fatalf("command env not filtered: %s", out)
	}
	if _, err := getEnv.Execute(context.Background(), `{"name":"FOREST_TEST_SECRET_DSN"}`); err == nil {
		t.Fatal("get_env must refuse names outside the allow-list")
	}
	if v, err := getEnv.Execute(context.Background(), `{"name":"PATH"}`); err != nil || v == "" {
		t.Fatalf("get_env PATH: %q %v", v, err)
	}
	inherit := tools.DefaultShellConfig()
	inherit.InheritEnv = true
	for _, tl := range tools.ShellToolkit(inherit).Tools {
		if tl.Name == "run_command" {
			out, _ := tl.Execute(context.Background(), `{"command":"env"}`)
			if !strings.Contains(out, "FOREST_TEST_SECRET_DSN") {
				t.Fatal("InheritEnv should pass the full environment")
			}
		}
	}
}
