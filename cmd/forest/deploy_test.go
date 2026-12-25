package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/cmd/forest/internal/deploy"
)

func offlineDeployCLI(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	for _, name := range []string{"PATH", "RAILWAY_TOKEN", "RAILWAY_API_TOKEN", "RENDER_API_KEY", "BETTERSTACK_KUBECONFIG"} {
		t.Setenv(name, "")
	}
}

func TestDeployPreview(t *testing.T) {
	offlineDeployCLI(t)
	sha := strings.Repeat("aB", 20)
	image := "ghcr.io/team/trails@sha256:" + strings.Repeat("1", 64)
	for _, tc := range []struct {
		args, revision, requires string
		target                   deploy.Target
	}{
		{"railway --service svc-1 --environment env-2", sha, "RAILWAY_TOKEN",
			deploy.Target{Provider: "railway", Service: "svc-1", Environment: "env-2"}},
		{"render --service srv-abc", sha, "RENDER_API_KEY",
			deploy.Target{Provider: "render", Service: "srv-abc"}},
		{"betterstack --service api --namespace prod --container web", image, "BETTERSTACK_KUBECONFIG",
			deploy.Target{Provider: "betterstack", Service: "api", Namespace: "prod", Container: "web"}},
	} {
		t.Run(tc.target.Provider, func(t *testing.T) {
			args := strings.Fields("deploy " + tc.args + " --revision " + tc.revision)
			out, err := testCLI(t, args...)
			if err != nil || !strings.Contains(out, "--apply") || !strings.Contains(out, strings.ToLower(tc.revision)) ||
				!strings.Contains(out, tc.target.Service) || !strings.Contains(out, tc.requires) {
				t.Fatalf("text preview: %s (%v)", out, err)
			}
			out, err = testCLI(t, append(args, "--json")...)
			var got deploy.Plan
			if err != nil || json.Unmarshal([]byte(out), &got) != nil || got.Target != tc.target ||
				got.Action == "" || got.Revision != strings.ToLower(tc.revision) || !strings.Contains(got.Requires, tc.requires) {
				t.Fatalf("JSON preview: %s (%v)", out, err)
			}
		})
	}
	if files, err := os.ReadDir("."); err != nil || len(files) != 0 {
		t.Fatalf("preview left files: %v (%v)", files, err)
	}
}

func TestDeployValidation(t *testing.T) {
	offlineDeployCLI(t)
	sha := strings.Repeat("a", 40)
	for _, args := range []string{
		"unknown --service svc --revision " + sha,
		"render --revision " + sha,
		"render --service srv-1",
		"render --service srv-1 --revision HEAD",
		"render --service srv-1 --environment extra --revision " + sha,
		"render --service srv-1 --wait --revision " + sha,
		"railway --service svc-1 --revision " + sha,
		"railway --service ../other --environment prod --revision " + sha,
		"betterstack --service api --namespace prod --container web --revision ghcr.io/team/app:latest",
		"status render --service srv-1 --id ../other",
		"status render --service srv-1 --id dep-1 --timeout=0s",
		"status render --service srv-1 --id dep-1 --apply",
		"init railway --service svc-1",
		"init render --service srv-1 --branch release/*",
		"init betterstack --service api --namespace prod --container web --image ghcr.io/team/app:latest",
	} {
		if out, err := testCLI(t, strings.Fields("deploy "+args)...); err == nil {
			t.Errorf("accepted %q: %s", args, out)
		}
	}
	if files, err := os.ReadDir("."); err != nil || len(files) != 0 {
		t.Fatalf("invalid flags left files: %v (%v)", files, err)
	}
}

func TestDeployInit(t *testing.T) {
	offlineDeployCLI(t)
	args := []string{"deploy", "init", "betterstack", "--service", "api", "--namespace", "prod", "--container", "web",
		"--branch", "release/v1", "--image", "ghcr.io/team/trails"}
	preview, err := testCLI(t, append(args, "--print")...)
	if err != nil || !strings.Contains(preview, "ghcr.io/team/trails") || !strings.Contains(preview, "release/v1") ||
		!strings.Contains(preview, "forest deploy betterstack") {
		t.Fatalf("workflow preview: %v\n%s", err, preview)
	}
	if _, err := os.Stat(".github"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("--print touched .github: %v", err)
	}
	const path = ".github/workflows/forest-betterstack.yml"
	out, err := testCLI(t, args...)
	if err != nil || !strings.Contains(filepath.ToSlash(out), path) {
		t.Fatalf("init: %s (%v)", out, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != preview {
		t.Fatalf("workflow differs from preview: %v", err)
	}
	if err := os.WriteFile(path, []byte("customized"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := testCLI(t, args...); !errors.Is(err, os.ErrExist) {
		t.Fatalf("expected overwrite refusal, got %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "customized" {
		t.Fatalf("changed an existing workflow: %q (%v)", data, err)
	}
}

func TestDeployInitKeepsWorkflowInsideProject(t *testing.T) {
	offlineDeployCLI(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, ".github"); err != nil {
		t.Skipf("requires directory symlinks: %v", err)
	}
	if _, err := testCLI(t, "deploy", "init", "render", "--service", "srv-1"); err == nil {
		t.Fatal("accepted a .github directory outside the project")
	}
	if files, err := os.ReadDir(outside); err != nil || len(files) != 0 {
		t.Fatalf("wrote outside project: %v (%v)", files, err)
	}
}
