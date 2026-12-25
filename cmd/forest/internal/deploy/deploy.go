// Package deploy submits immutable revisions to existing application targets.
// The CLI and MCP server share the same validation and provider adapters.
package deploy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

type Target struct {
	Provider    string `json:"provider"`
	Service     string `json:"service"`
	Environment string `json:"environment,omitempty"`
	Namespace   string `json:"namespace,omitempty"`
	Container   string `json:"container,omitempty"`
}

type Result struct {
	Provider string `json:"provider"`
	ID       string `json:"id,omitempty"`
	State    string `json:"state"`
	Notice   string `json:"notice,omitempty"`
	Revision string `json:"revision,omitempty"`
}

type Plan struct {
	Target   Target `json:"target"`
	Revision string `json:"revision"`
	Action   string `json:"action"`
	Requires string `json:"requires"`
}

var (
	webID     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	commitSHA = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
)

func (t Target) Validate() error {
	switch t.Provider {
	case "betterstack":
		if t.Environment != "" {
			return errors.New("environment is only for Railway")
		}
		return validateCloudTarget(t)
	case "railway", "render":
		if !webID.MatchString(t.Service) {
			return errors.New("supply a valid service ID")
		}
		if t.Namespace != "" || t.Container != "" {
			return errors.New("namespace and container are only for Better Stack")
		}
		if t.Provider == "railway" && !webID.MatchString(t.Environment) {
			return errors.New("supply a Railway environment ID")
		}
		if t.Provider == "render" && t.Environment != "" {
			return errors.New("environment is only for Railway")
		}
		return nil
	default:
		return errors.New("choose railway, render or betterstack")
	}
}

// Preview is deliberately offline. It does not inspect credentials, Git or kubeconfig.
func Preview(t Target, revision string) (Plan, error) {
	if err := t.Validate(); err != nil {
		return Plan{}, err
	}
	p := Plan{Target: t, Revision: revision}
	if t.Provider == "betterstack" {
		if err := validateCloud(t, revision); err != nil {
			return Plan{}, err
		}
		p.Requires = "kubectl and BETTERSTACK_KUBECONFIG"
		p.Action = "Update the container image in the existing Kubernetes Deployment"
	} else {
		if !commitSHA.MatchString(revision) {
			return Plan{}, errors.New("supply the full 40-character Git SHA of an already pushed commit")
		}
		p.Revision = strings.ToLower(revision)
		p.Requires = "RENDER_API_KEY"
		if t.Provider == "railway" {
			p.Requires = "RAILWAY_TOKEN or RAILWAY_API_TOKEN"
		}
		p.Action = "Deploy this commit from the service's connected repository"
	}
	return p, nil
}

type Client struct {
	HTTP         *http.Client
	pollInterval time.Duration
}

// Apply submits once. A wait error returns the last deployment ID to allow
// resuming with Status without accidentally submitting a second deployment.
func (c Client) Apply(ctx context.Context, t Target, revision string, wait bool) (Result, error) {
	p, err := Preview(t, revision)
	if err != nil {
		return Result{}, err
	}
	if err = ctx.Err(); err != nil {
		return Result{}, err
	}
	var r Result
	if t.Provider == "betterstack" {
		if err := cloudCredentials(); err != nil {
			return Result{}, err
		}
		r, err = submitCloud(ctx, t, p.Revision)
	} else {
		if err := webCredentials(t.Provider); err != nil {
			return Result{}, err
		}
		r, err = submitWeb(ctx, c.HTTP, t, p.Revision)
	}
	if err != nil {
		return r, err
	}
	if r.State == "pending" && r.ID == "" {
		r.Notice = "deployment queued without an ID, check the provider dashboard before retrying"
		if wait {
			return r, errors.New(r.Notice)
		}
	}
	if wait && r.State == "pending" {
		return c.poll(ctx, t, r, p.Revision)
	}
	return checkResult(r, p.Revision)
}

func (c Client) Status(ctx context.Context, t Target, id string, wait bool) (Result, error) {
	if err := t.Validate(); err != nil {
		return Result{}, err
	}
	if t.Provider == "betterstack" {
		if err := validateCloud(t, id); err != nil {
			return Result{}, err
		}
		if err := cloudCredentials(); err != nil {
			return Result{}, err
		}
	} else {
		if !webID.MatchString(id) {
			return Result{}, errors.New("supply a valid deployment ID")
		}
		if err := webCredentials(t.Provider); err != nil {
			return Result{}, err
		}
	}
	r, err := c.fetch(ctx, t, id)
	if err != nil {
		return r, err
	}
	if wait && r.State == "pending" {
		return c.poll(ctx, t, r, r.Revision)
	}
	return checkResult(r, "")
}

func (c Client) fetch(ctx context.Context, t Target, id string) (Result, error) {
	if t.Provider == "betterstack" {
		return statusCloud(ctx, t, id)
	}
	return statusWeb(ctx, c.HTTP, t, id)
}

func checkResult(r Result, revision string) (Result, error) {
	if revision != "" && r.Revision != "" && r.Revision != revision {
		return r, errors.New("provider reported a different deployment revision")
	}
	switch r.State {
	case "live", "pending":
		return r, nil
	case "failed":
		return r, errors.New("deployment failed, check the provider logs")
	default:
		return r, errors.New("unexpected deployment state")
	}
}

func (c Client) poll(ctx context.Context, t Target, r Result, revision string) (Result, error) {
	if _, err := checkResult(r, revision); err != nil {
		return r, err
	}
	interval := c.pollInterval
	if interval <= 0 {
		interval = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for r.State == "pending" {
		select {
		case <-ctx.Done():
			return r, fmt.Errorf("stopped waiting, deployment may still be running: %w", ctx.Err())
		case <-ticker.C:
			next, err := c.fetch(ctx, t, r.ID)
			if err != nil {
				return r, fmt.Errorf("check deployment status: %w", err)
			}
			if next.ID != r.ID {
				return r, errors.New("provider returned a different deployment ID")
			}
			if next.Revision == "" {
				next.Revision = r.Revision
			}
			if revision == "" {
				revision = next.Revision
			}
			if _, err := checkResult(next, revision); err != nil {
				return next, err
			}
			r = next
		}
	}
	return r, nil
}
