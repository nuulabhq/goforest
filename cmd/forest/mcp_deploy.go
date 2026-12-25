package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nuulabhq/goforest/cmd/forest/internal/deploy"
	"github.com/nuulabhq/goforest/mcp"
)

type planInput struct {
	Target   *deploy.Target `json:"target,omitempty" jsonschema:"Provider and target IDs. Omit when the server has a pinned target."`
	Revision string         `json:"revision" jsonschema:"Full Git commit SHA or fully qualified image digest for Better Stack"`
}
type workflowInput struct {
	Target *deploy.Target `json:"target,omitempty"`
	Branch string         `json:"branch,omitempty"`
	Image  string         `json:"image,omitempty" jsonschema:"Optional GHCR repository for a Better Stack workflow"`
}
type initInput struct {
	Project string `json:"project,omitempty"`
	Branch  string `json:"branch" jsonschema:"Literal branch reviewed in forest_deploy_workflow"`
	Confirm bool   `json:"confirm" jsonschema:"Set after approval of this project's workflow and branch"`
}
type applyInput struct {
	Revision string `json:"revision"`
	Confirm  bool   `json:"confirm" jsonschema:"Set only after approval of this target and revision"`
}
type statusInput struct {
	ID string `json:"id" jsonschema:"Deployment ID returned by Forest or full image reference for Better Stack"`
}

func (c *cliServer) resolve(t *deploy.Target) (deploy.Target, error) {
	if t == nil {
		return c.target, c.target.Validate()
	}
	if c.target.Provider != "" && *t != c.target {
		return deploy.Target{}, errors.New("target does not match the configured deployment target")
	}
	return *t, t.Validate()
}

func (c *cliServer) checkImage(revision string) error {
	if c.image != "" && !strings.HasPrefix(revision, c.image+"@sha256:") {
		return errors.New("use the configured image repository with a sha256 digest")
	}
	return nil
}

func (c *cliServer) deployTools(srv *mcp.Server) {
	mcp.AddTool(srv, "forest_deploy_plan", "Validate a release offline. Supply target.provider plus target.service, environment for Railway, namespace and container for Better Stack. Omit target to use the configured target.", func(_ context.Context, in planInput) (deploy.Plan, error) {
		t, err := c.resolve(in.Target)
		if err != nil {
			return deploy.Plan{}, err
		}
		if err := c.checkImage(in.Revision); err != nil {
			return deploy.Plan{}, err
		}
		return deploy.Preview(t, in.Revision)
	}, mcp.ReadOnly(), mcp.OpenWorld(false))
	mcp.AddTool(srv, "forest_deploy_workflow", "Preview the GitHub Actions workflow for forest deploy init. Returns YAML for review without writing or pushing files.", func(_ context.Context, in workflowInput) (cliOutput, error) {
		t, err := c.resolve(in.Target)
		if err != nil {
			return cliOutput{}, err
		}
		if in.Branch == "" {
			in.Branch = "main"
		}
		if c.image != "" {
			if in.Image != "" && in.Image != c.image {
				return cliOutput{}, errors.New("use the configured image repository")
			}
			in.Image = c.image
		}
		yaml, err := deploy.Workflow(t, in.Branch, in.Image)
		return cliOutput{Output: yaml}, err
	}, mcp.ReadOnly(), mcp.OpenWorld(false))
	if c.target.Provider == "" {
		return
	}
	mcp.AddTool(srv, "forest_deploy_status", "Check one rollout on the server's configured target. Never submits a deployment.", func(ctx context.Context, in statusInput) (deploy.Result, error) {
		if err := c.checkImage(in.ID); err != nil {
			return deploy.Result{}, err
		}
		if c.target.Provider == "betterstack" {
			if err := deploy.CheckCloudWorkspace(c.root); err != nil {
				return deploy.Result{}, err
			}
		}
		return c.client.Status(ctx, c.target, in.ID, false)
	}, mcp.ReadOnly(), mcp.OpenWorld(true))
	if !c.allowDeploy {
		return
	}
	mcp.AddTool(srv, "forest_deploy_init", "Write the approved GitHub Actions workflow for the configured target. Never overwrites, commits, pushes or contacts the provider.", func(ctx context.Context, in initInput) (cliOutput, error) {
		if !in.Confirm {
			return cliOutput{}, errors.New("review the workflow and confirm the branch before saving")
		}
		yaml, err := deploy.Workflow(c.target, in.Branch, c.image)
		if err != nil {
			return cliOutput{}, err
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if err := ctx.Err(); err != nil {
			return cliOutput{}, err
		}
		dir, err := c.projectDir(in.Project, "deploy")
		if err != nil {
			return cliOutput{}, err
		}
		path, err := writeWorkflow(dir, c.target.Provider, yaml)
		if err != nil {
			return cliOutput{}, err
		}
		return cliOutput{Output: "Created " + path + ". Review the file and configure FOREST_CLI_VERSION and provider secrets before committing."}, nil
	}, mcp.Destructive(), mcp.OpenWorld(false))
	if c.approvedRevision == "" {
		return
	}
	mcp.AddTool(srv, "forest_deploy_apply", "Submit an approved immutable revision to "+c.target.Provider+" service "+c.target.Service+" once. Check forest_deploy_status with its ID instead of submitting again.", func(ctx context.Context, in applyInput) (deploy.Result, error) {
		if !in.Confirm {
			return deploy.Result{}, errors.New("review the deployment plan and confirm the release first")
		}
		if err := c.checkImage(in.Revision); err != nil {
			return deploy.Result{}, err
		}
		if c.target.Provider == "betterstack" {
			if err := deploy.CheckCloudWorkspace(c.root); err != nil {
				return deploy.Result{}, err
			}
		}
		c.mu.Lock()
		if in.Revision != c.approvedRevision || c.submitted {
			c.mu.Unlock()
			return deploy.Result{}, errors.New("revision lacks an unused operator approval")
		}
		// A transport error may arrive after the provider accepted the release.
		c.submitted = true
		c.mu.Unlock()
		r, err := c.client.Apply(ctx, c.target, in.Revision, false)
		if err != nil && r.ID != "" {
			return r, fmt.Errorf("deployment %s (%s): %w", r.ID, r.State, err)
		}
		return r, err
	}, mcp.Destructive(), mcp.OpenWorld(true))
}
