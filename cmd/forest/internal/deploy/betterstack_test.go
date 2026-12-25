package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

var (
	cloudTarget = Target{Provider: "betterstack", Service: "trail-api", Namespace: "production", Container: "app"}
	cloudImage  = "ghcr.io/forest/trail-api@sha256:" + strings.Repeat("a", 64)
)

func TestBetterStackPreview(t *testing.T) {
	t.Setenv("BETTERSTACK_KUBECONFIG", "")
	t.Setenv("PATH", "")
	if p, err := Preview(cloudTarget, cloudImage); err != nil || p.Revision != cloudImage {
		t.Fatalf("offline preview: %+v, %v", p, err)
	}
	if err := ValidateImageRepository("registry.example.com:5000/org/unit_test/api-v1"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"app", "team/app", "ghcr.io/a/", "ghcr.io/app:tag", "-bad.io/app",
		"ghcr.io/a/../b", "ghcr.io/a//b", "https://ghcr.io/a", "ghcr.io:65536/a", "ghcr.io/a\n", "ghcr.io/a;b"} {
		if err := ValidateImageRepository(name); err == nil {
			t.Errorf("accepted repository %q", name)
		}
	}
	for _, image := range []string{"", "ghcr.io/app:latest", cloudImage + "0", cloudImage[:len(cloudImage)-1],
		strings.Replace(cloudImage, "@", ":tag@", 1), strings.Replace(cloudImage, "sha256", "sha1", 1)} {
		if _, err := Preview(cloudTarget, image); err == nil {
			t.Errorf("accepted image %q", image)
		}
	}
	for _, field := range []string{"", "--all", "a/b", "*.x", "A", ".", "a..b", "a-", strings.Repeat("x", 64)} {
		deployment, namespace, container := cloudTarget, cloudTarget, cloudTarget
		deployment.Service, namespace.Namespace, container.Container = field, field, field
		for _, target := range []Target{deployment, namespace, container} {
			if _, err := Preview(target, cloudImage); err == nil {
				t.Errorf("accepted target %+v", target)
			}
		}
	}
}

func cloudFixture(t *testing.T, dir, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o700); err != nil {
		t.Fatal(err)
	}
}

// Install a fake kubectl as the only executable on PATH. No cluster or kubeconfig is used.
func fakeKubectl(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("test fixture uses a POSIX script")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("BETTERSTACK_KUBECONFIG", filepath.Join(dir, "cluster"))
	t.Setenv("KUBECONFIG", "other-cluster")
	t.Setenv("RENDER_API_KEY", "private")
	t.Setenv("RAILWAY_TOKEN", "private")
	cloudFixture(t, dir, "cluster", "fixture-only")
	cloudFixture(t, dir, "kubectl", `#!/bin/sh
set -eu
[ -z "${KUBECONFIG-}${RENDER_API_KEY-}${RAILWAY_TOKEN-}${BETTERSTACK_KUBECONFIG-}" ]
[ "$2" = deployment.apps/trail-api ]
printf '%s\n' "$1" >> calls
if [ "$1" = patch ]; then
  [ "$3" = --type=json ] && [ "$4" = --patch ] || exit 1
  printf '%s' "$5" > patch
  file=patched.json
  shift 5
elif [ "$1" = get ]; then
  file=first.json
  if [ -f patch ]; then file=final.json; fi
  shift 2
else
  exit 1
fi
[ "$*" = "--kubeconfig $PWD/cluster --namespace production --request-timeout=20s -o json" ]
/bin/cat "$file"
`)
	return dir
}

func cloudJSON(image string, generation, observed int) string {
	return fmt.Sprintf(`{"kind":"Deployment","apiVersion":"apps/v1",
	"metadata":{"name":"trail-api","namespace":"production","resourceVersion":"42","generation":%d},
	"spec":{"replicas":2,"template":{"spec":{"containers":[{"name":"sidecar","image":"other"},{"name":"app","image":%q}]}}},
	"status":{"observedGeneration":%d,"replicas":2,"updatedReplicas":2,"readyReplicas":2,"availableReplicas":2}}`, generation, image, observed)
}

func TestBetterStackApplyAndWait(t *testing.T) {
	dir := fakeKubectl(t)
	cloudFixture(t, dir, "first.json", cloudJSON("old", 3, 3))
	cloudFixture(t, dir, "patched.json", cloudJSON(cloudImage, 4, 3))
	cloudFixture(t, dir, "final.json", cloudJSON(cloudImage, 4, 4))
	client := Client{pollInterval: time.Millisecond}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	r, err := client.Apply(ctx, cloudTarget, cloudImage, true)
	if err != nil || r.State != "live" || r.ID != cloudImage || r.Revision != cloudImage {
		t.Fatalf("apply: %+v, %v", r, err)
	}
	body, err := os.ReadFile(filepath.Join(dir, "patch"))
	var patch []struct{ Op, Path, Value string }
	if err != nil || json.Unmarshal(body, &patch) != nil || len(patch) != 2 ||
		patch[0].Op != "test" || patch[0].Path != "/metadata/resourceVersion" || patch[0].Value != "42" ||
		patch[1].Op != "replace" || patch[1].Path != "/spec/template/spec/containers/1/image" || patch[1].Value != cloudImage {
		t.Fatalf("unexpected patch: %s (%v)", body, err)
	}
	if r, err := client.Apply(ctx, cloudTarget, cloudImage, false); err != nil || r.State != "live" {
		t.Fatalf("repeat apply: %+v, %v", r, err)
	}
	if calls, err := os.ReadFile(filepath.Join(dir, "calls")); err != nil || string(calls) != "get\npatch\nget\nget\n" {
		t.Fatalf("calls: %q (%v)", calls, err)
	}
}

func TestBetterStackRejectsUnconfirmedPatch(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"same generation", cloudJSON(cloudImage, 3, 3)},
		{"different digest", cloudJSON("another-image", 4, 4)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := fakeKubectl(t)
			cloudFixture(t, dir, "first.json", cloudJSON("old", 3, 3))
			cloudFixture(t, dir, "patched.json", tc.body)
			if r, err := (Client{}).Apply(t.Context(), cloudTarget, cloudImage, false); err == nil || r.State == "live" {
				t.Fatalf("accepted unconfirmed patch: %+v, %v", r, err)
			}
		})
	}
}

func TestBetterStackRollout(t *testing.T) {
	dir := fakeKubectl(t)
	ready := cloudJSON(cloudImage, 4, 4)
	for _, tc := range []struct{ name, body, state string }{
		{"stale", cloudJSON(cloudImage, 4, 3), "pending"},
		{"updating", strings.Replace(ready, `"updatedReplicas":2`, `"updatedReplicas":1`, 1), "pending"},
		{"old pods", strings.Replace(ready, `"replicas":2,"updated`, `"replicas":3,"updated`, 1), "pending"},
		{"unready", strings.Replace(ready, `"readyReplicas":2`, `"readyReplicas":1`, 1), "pending"},
		{"unavailable", strings.Replace(ready, `"status":{`, `"status":{"conditions":[{"type":"Available","status":"False"}],`, 1), "pending"},
		{"superseded", cloudJSON("another-image", 5, 5), "failed"},
		{"deadline", strings.Replace(ready, `"status":{`, `"status":{"conditions":[{"type":"Progressing","status":"False","reason":"ProgressDeadlineExceeded"}],`, 1), "failed"},
		{"replica failure", strings.Replace(ready, `"status":{`, `"status":{"conditions":[{"type":"ReplicaFailure","status":"True"}],`, 1), "failed"},
		{"wrong deployment", strings.Replace(ready, "trail-api", "another", 1), ""},
		{"different namespace", strings.Replace(ready, "production", "staging", 1), ""},
		{"missing container", strings.Replace(ready, `"app"`, `"other"`, 1), ""},
		{"duplicate container", strings.Replace(ready, "sidecar", "app", 1), ""},
		{"paused", strings.Replace(ready, `"replicas":2`, `"replicas":2,"paused":true`, 1), ""},
		{"scaled to zero", strings.Replace(ready, `"replicas":2`, `"replicas":0`, 1), ""},
		{"multiple responses", ready + ready, ""},
		{"invalid response", "secret", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cloudFixture(t, dir, "first.json", tc.body)
			r, err := (Client{}).Status(t.Context(), cloudTarget, cloudImage, false)
			if r.State != tc.state || (err != nil) != (tc.state == "" || tc.state == "failed") ||
				(err != nil && strings.Contains(err.Error(), "secret")) {
				t.Fatalf("status: %+v, %v", r, err)
			}
		})
	}
}

func TestBetterStackTrustedPaths(t *testing.T) {
	dir := fakeKubectl(t)
	root := t.TempDir()
	if err := CheckCloudWorkspace(root); err != nil {
		t.Fatal(err)
	}
	if err := CheckCloudWorkspace(dir); err == nil {
		t.Error("accepted kubectl from the writable workspace")
	}
	cloudFixture(t, root, "cluster", "untrusted")
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(root, "cluster"), link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BETTERSTACK_KUBECONFIG", link)
	if err := CheckCloudWorkspace(root); err == nil {
		t.Error("accepted linked config within the writable workspace")
	}
	for _, path := range []string{"", "cluster", dir, filepath.Join(dir, "missing")} {
		t.Setenv("BETTERSTACK_KUBECONFIG", path)
		if cloudCredentials() == nil {
			t.Errorf("accepted kubeconfig %q", path)
		}
	}
}

func TestBetterStackKubectlErrors(t *testing.T) {
	dir := fakeKubectl(t)
	cloudFixture(t, dir, "kubectl", "#!/bin/sh\necho sensitive >&2\necho secret\nexit 1\n")
	if _, err := submitCloud(t.Context(), cloudTarget, cloudImage); err == nil ||
		strings.Contains(err.Error(), "sensitive") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("expected a sanitized kubectl failure, got %v", err)
	}
	cloudFixture(t, dir, "kubectl", "#!/bin/sh\nexec /bin/sleep 10\n")
	ctx, cancel := context.WithTimeout(t.Context(), 75*time.Millisecond)
	defer cancel()
	if _, err := statusCloud(ctx, cloudTarget, cloudImage); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("kubectl ignored cancellation: %v", err)
	}
}
