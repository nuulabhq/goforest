package deploy

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestWorkflow(t *testing.T) {
	for _, tc := range []struct {
		target Target
		secret string
		flag   string
	}{
		{Target{Provider: "render", Service: "srv-forest"}, "RENDER_API_KEY", `--revision "$GITHUB_SHA"`},
		{Target{Provider: "railway", Service: "app-1", Environment: "production"}, "RAILWAY_TOKEN", `--environment "$ENVIRONMENT" --revision "$GITHUB_SHA"`},
		{Target{Provider: "betterstack", Service: "api", Namespace: "prod", Container: "server"}, "BETTERSTACK_KUBECONFIG", `--namespace "$NAMESPACE" --container "$CONTAINER" --revision "$REVISION"`},
	} {
		t.Run(tc.target.Provider, func(t *testing.T) {
			t.Setenv(tc.secret, "local-credential")
			data, err := Workflow(tc.target, "release/v1.2", "")
			if err != nil {
				t.Fatal(err)
			}
			var workflow struct {
				On   map[string]struct{ Branches []string }
				Jobs map[string]struct {
					Needs       string
					Permissions map[string]string
					Steps       []struct {
						Run, Uses string
						Env       map[string]string
					}
				}
			}
			if err := yaml.Unmarshal([]byte(data), &workflow); err != nil {
				t.Fatal(err)
			}
			if branches := workflow.On["push"].Branches; len(workflow.On) != 1 || len(branches) != 1 || branches[0] != "release/v1.2" {
				t.Fatalf("unexpected triggers: %+v", workflow.On)
			}
			if strings.Contains(data, "local-credential") || !strings.Contains(data, "vars.FOREST_CLI_VERSION") ||
				!strings.Contains(data, "pnpm build") || !strings.Contains(data, "go test -race ./...") {
				t.Fatal("workflow exposed a credential or skipped version selection or testing")
			}
			deploy := workflow.Jobs["deploy"]
			if len(deploy.Steps) == 0 {
				t.Fatal("no deployment")
			}
			last := deploy.Steps[len(deploy.Steps)-1]
			secret := "${{ secrets." + tc.secret + " }}"
			envName := tc.secret
			if tc.target.Provider == "betterstack" {
				envName = "KUBECONFIG_YAML"
			}
			if strings.Count(data, secret) != 1 || last.Env[envName] != secret {
				t.Fatal("provider credential must appear only in the final deployment step")
			}
			for _, step := range deploy.Steps {
				if strings.HasPrefix(step.Uses, "actions/checkout") {
					t.Fatal("deploy must run without the project checkout")
				}
			}
			if last.Env["SERVICE"] != tc.target.Service || last.Env["ENVIRONMENT"] != tc.target.Environment ||
				last.Env["NAMESPACE"] != tc.target.Namespace || last.Env["CONTAINER"] != tc.target.Container ||
				!strings.Contains(last.Run, "forest deploy "+tc.target.Provider+` --service "$SERVICE" `+tc.flag+" --apply --wait") {
				t.Fatalf("incorrect deploy step: %+v", last)
			}
			publish, ok := workflow.Jobs["publish"]
			if tc.target.Provider == "betterstack" {
				if !ok || publish.Needs != "test" || deploy.Needs != "publish" || publish.Permissions["packages"] != "write" ||
					last.Env["REVISION"] != "${{ needs.publish.outputs.revision }}" ||
					!strings.Contains(data, "ghcr.io/${{ github.repository }}") || !strings.Contains(data, "revision=$image@$digest") ||
					!strings.Contains(last.Run, `trap 'rm -f "$BETTERSTACK_KUBECONFIG"' EXIT`) {
					t.Fatal("missing tested image publication, pinned rollout, or kubeconfig cleanup")
				}
			} else if ok || deploy.Needs != "test" || strings.Contains(data, "packages: write") {
				t.Fatal("Git hosts need only the tested commit")
			}
		})
	}
}

func TestWorkflowValidation(t *testing.T) {
	cloud := Target{Provider: "betterstack", Service: "app", Namespace: "prod", Container: "server"}
	image := "ghcr.io/forest/trails"
	if got, err := Workflow(cloud, "main", image); err != nil || !strings.Contains(got, "IMAGE: '"+image+"'") {
		t.Fatalf("custom image: %v", err)
	}
	for _, branch := range []string{"", "HEAD", "*", "feat/**", "a+b", "!main", "[ab]", "a..b", ".foo", "a.lock", "a//b", "main\nname: fail", "${{ github.actor }}", "main'"} {
		if _, err := Workflow(cloud, branch, ""); err == nil {
			t.Errorf("accepted branch %q", branch)
		}
	}
	for _, repo := range []string{"docker.io/team/app", "ghcr.io/app", "ghcr.io/team/app:latest", "ghcr.io/org/a\n", "ghcr.io/team/${{ secrets.TOKEN }}"} {
		if _, err := Workflow(cloud, "main", repo); err == nil {
			t.Errorf("accepted image %q", repo)
		}
	}
	if _, err := Workflow(Target{Provider: "render", Service: "srv-abc"}, "main", image); err == nil {
		t.Error("accepted an image for a Git deploy")
	}
	if _, err := Workflow(Target{Provider: "railway", Service: "abc", Environment: "${{ secrets.TOKEN }}"}, "main", ""); err == nil {
		t.Error("accepted unsafe target")
	}
}
