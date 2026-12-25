package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/nuulabhq/goforest/cmd/forest/internal/deploy"
	"github.com/spf13/cobra"
)

func bindTarget(cmd *cobra.Command, t *deploy.Target) {
	f := cmd.Flags()
	f.StringVar(&t.Service, "service", "", "Connected service ID, or Kubernetes Deployment name")
	f.StringVar(&t.Environment, "environment", "", "Railway environment ID")
	f.StringVar(&t.Namespace, "namespace", "", "Better Stack Kubernetes namespace")
	f.StringVar(&t.Container, "container", "", "Container name in the Better Stack Deployment")
}

func newDeployCmd() *cobra.Command {
	cmd := deploymentCommand(false)
	cmd.AddCommand(deploymentCommand(true), newDeployInitCmd())
	return cmd
}

func deploymentCommand(status bool) *cobra.Command {
	var t deploy.Target
	var revision, id string
	var apply, wait, asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "deploy <provider>",
		Short: "Preview or apply a pinned release to Railway, Render or Better Stack Cloud",
		Long:  "Choose railway, render or betterstack. The default is an offline plan. Use --apply to submit once. Local files are never uploaded.",
		Example: `  forest deploy render --service srv-abc --revision "$(git rev-parse HEAD)"
  forest deploy railway --service svc-id --environment env-id --revision "$GITHUB_SHA" --apply --wait
  forest deploy betterstack --service api --namespace prod --container web --revision "$IMAGE_WITH_DIGEST" --apply --wait`,
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{"railway", "render", "betterstack"},
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			t.Provider = args[0]
			out := cmd.OutOrStdout()
			if !status && !apply {
				if wait {
					return fmt.Errorf("--wait requires --apply or deploy status")
				}
				p, err := deploy.Preview(t, revision)
				if err != nil {
					return err
				}
				if asJSON {
					return json.NewEncoder(out).Encode(p)
				}
				fmt.Fprintf(out, "Plan only · %s\n  %s\n  Service: %s\n", t.Provider, p.Action, t.Service)
				if t.Environment != "" {
					fmt.Fprintln(out, "  Environment:", t.Environment)
				}
				if t.Namespace != "" {
					fmt.Fprintf(out, "  Namespace: %s\n  Container: %s\n", t.Namespace, t.Container)
				}
				fmt.Fprintf(out, "  Revision: %s\n  Requires: %s\nRun again with --apply to deploy.\n", p.Revision, p.Requires)
				return nil
			}
			if timeout <= 0 {
				return fmt.Errorf("timeout must be positive")
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			var r deploy.Result
			var err error
			client := deploy.Client{}
			if status {
				r, err = client.Status(ctx, t, id, wait)
			} else {
				r, err = client.Apply(ctx, t, revision, wait)
			}
			if r.State != "" {
				if asJSON {
					if e := json.NewEncoder(out).Encode(r); e != nil {
						return e
					}
				} else {
					fmt.Fprintf(out, "%s · %s\n", r.Provider, r.State)
					if r.ID != "" {
						fmt.Fprintln(out, "  Deployment ID:", r.ID)
					} else if r.State == "pending" {
						fmt.Fprintln(out, "  Queued without an ID. Follow the deployment in the provider dashboard.")
					}
					if r.Revision != "" {
						fmt.Fprintln(out, "  Revision:", r.Revision)
					}
				}
			}
			return err
		},
	}
	bindTarget(cmd, &t)
	f := cmd.Flags()
	if status {
		cmd.Use = "status <provider>"
		cmd.Short = "Check an existing deployment without submitting a new one"
		cmd.Long = ""
		cmd.Example = "  forest deploy status render --service srv-abc --id dep-xyz --wait"
		f.StringVar(&id, "id", "", "Deployment ID returned on submit (full image reference for Better Stack)")
	} else {
		f.StringVar(&revision, "revision", "", "Pushed Git SHA, or registry/repo@sha256:digest for Better Stack")
		f.BoolVar(&apply, "apply", false, "Submit this deployment to the provider")
	}
	f.BoolVar(&wait, "wait", false, "Wait for a successful rollout or report failure")
	f.BoolVar(&asJSON, "json", false, "Return a machine-readable plan or result")
	f.DurationVar(&timeout, "timeout", 15*time.Minute, "Deadline for submission and status polling")
	return cmd
}

func newDeployInitCmd() *cobra.Command {
	var t deploy.Target
	var branch, image string
	var printOnly bool
	cmd := &cobra.Command{
		Use: "init <provider>", Short: "Generate a GitHub Actions workflow to test and deploy on push",
		Args:    cobra.ExactArgs(1),
		Example: "  forest deploy init render --service srv-abc --branch main --print",
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			t.Provider = args[0]
			yaml, err := deploy.Workflow(t, branch, image)
			if err != nil {
				return err
			}
			if printOnly {
				_, err = io.WriteString(cmd.OutOrStdout(), yaml)
				return err
			}
			path, err := writeWorkflow(".", t.Provider, yaml)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Created %s\nReview the workflow, configure FOREST_CLI_VERSION and provider secrets, then commit it to enable deployment on pushes to %s.\n", path, branch)
			return nil
		},
	}
	bindTarget(cmd, &t)
	cmd.Flags().StringVar(&branch, "branch", "main", "Branch that triggers a deployment")
	cmd.Flags().StringVar(&image, "image", "", "GHCR repository for Better Stack, defaults to the current GitHub repository")
	cmd.Flags().BoolVar(&printOnly, "print", false, "Preview the workflow without writing files")
	return cmd
}

func writeWorkflow(dir, provider, yaml string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	path := ".github/workflows/forest-" + provider + ".yml"
	if err := root.MkdirAll(".github/workflows", 0755); err != nil {
		return "", err
	}
	file, err := root.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return "", err
	}
	_, err = io.WriteString(file, yaml)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = root.Remove(path)
		return "", err
	}
	return path, nil
}
