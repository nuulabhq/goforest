package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/blueprint/generate"
	"github.com/nuulabhq/goforest/cmd/forest/internal/builder"
	"github.com/nuulabhq/goforest/mcp"
)

func TestSDKPasswordHash(t *testing.T) {
	for _, password := range []string{"short", "a-test-secret-only-for-a-local-account"} {
		cmd := newSDKCmd()
		cmd.SetArgs([]string{"password-hash"})
		cmd.SetIn(strings.NewReader(password + "\n"))
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		err := cmd.Execute()
		if strings.Contains(out.String(), password) {
			t.Fatal("logged password")
		}
		if len(password) < 15 {
			if err == nil {
				t.Error("accepted a short password")
			}
		} else if err != nil || !auth.VerifyPassword(password, strings.TrimSpace(out.String())) {
			t.Fatal("failed to hash valid password", err)
		}
	}
}

func TestMCPSDKReviewAndDrift(t *testing.T) {
	root := t.TempDir()
	ctx := t.Context()
	srv, err := (&cliServer{root: root, profile: "blueprint", allowWrite: true}).server()
	if err != nil {
		t.Fatal(err)
	}
	client, err := mcp.NewTestClient(ctx, srv)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	in := blueprintInput{Task: "build a project with users and tasks", REST: true, Targets: []string{"swift", "dart", "kotlin"}, Read: []string{"Task:admin:id,title,completed"}}
	var plan blueprintResult
	var preview builder.Preview
	var receipt blueprintReceipt
	if err = client.CallToolJSON(ctx, "forest_plan", in, &plan); err != nil {
		t.Fatal(err)
	}
	if err = client.CallToolJSON(ctx, "forest_plan_diff", blueprintRef{ID: plan.ID}, &preview); err != nil {
		t.Fatal(err)
	}
	if err = client.CallToolJSON(ctx, "forest_sdk_sync", blueprintApply{ID: plan.ID, Digest: "stale"}, &receipt); err == nil {
		t.Fatal("accepted stale preview")
	}
	if err = client.CallToolJSON(ctx, "forest_sdk_sync", blueprintApply{ID: plan.ID, Digest: preview.ID}, &receipt); err != nil {
		t.Fatal(err)
	}
	var c generate.Contract
	if err = client.CallToolJSON(ctx, "forest_sdk_inspect", sdkInspect{Model: "Task"}, &c); err != nil || len(c.Models) != 1 || len(c.Models["Task"].Fields) != 3 || c.Models["Task"].Writable == nil {
		t.Fatal(err, c)
	}
	if err = client.CallToolJSON(ctx, "forest_sdk_inspect", sdkInspect{Model: "User"}, &c); err == nil {
		t.Fatal("private model exposed")
	}
	var current builder.SDKReport
	if err = client.CallToolJSON(ctx, "forest_sdk_validate", struct{}{}, &current); err != nil || !current.Current || len(current.Targets) != 4 {
		t.Fatal(err, current)
	}
	const filename = "sdk/forest.generated.ts"
	if err = os.Remove(filepath.Join(root, filename)); err != nil {
		t.Fatal(err)
	}
	var drift builder.SDKReport
	if err = client.CallToolJSON(ctx, "forest_sdk_diff", struct{}{}, &drift); err != nil || drift.Current || !slices.Contains(drift.Drift, filename) {
		t.Fatal(err, drift)
	}
	if _, err = os.Stat(filepath.Join(root, filename)); !os.IsNotExist(err) {
		t.Fatal("read-only diff regenerated a file")
	}
}
