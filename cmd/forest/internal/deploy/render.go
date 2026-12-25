package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

func renderDeploys(t Target) string {
	return "https://api.render.com/v1/services/" + t.Service + "/deploys"
}

func submitRender(ctx context.Context, client *http.Client, t Target, revision string) (Result, error) {
	raw, err := webRequest(ctx, client, "render", http.MethodPost, renderDeploys(t), map[string]string{"commitId": revision})
	if err != nil {
		return Result{}, err
	}
	// HTTP 202 can omit the deployment ID. Never guess it from the most
	// recent deployment, which could belong to a different push.
	if raw == nil {
		return Result{Provider: t.Provider, State: "pending", Revision: revision}, nil
	}
	result, err := decodeRender(raw)
	if err != nil {
		return result, err
	}
	if result.Revision != "" && !strings.EqualFold(result.Revision, revision) {
		return result, errors.New("render: deployment commit does not match the requested SHA")
	}
	result.Revision = revision
	return result, nil
}

func statusRender(ctx context.Context, client *http.Client, t Target, id string) (Result, error) {
	raw, err := webRequest(ctx, client, "render", http.MethodGet, renderDeploys(t)+"/"+id, nil)
	if err != nil {
		return Result{}, err
	}
	result, err := decodeRender(raw)
	if err != nil {
		return Result{}, err
	}
	if result.ID != id {
		return Result{}, errors.New("render: deployment ID does not match the request")
	}
	return result, nil
}

func decodeRender(raw []byte) (Result, error) {
	var d struct {
		ID, Status string
		Commit     struct{ ID string }
	}
	if json.Unmarshal(raw, &d) != nil || !webID.MatchString(d.ID) {
		return Result{}, errors.New("render: invalid deployment response, check deployment history before retrying")
	}
	result := Result{Provider: "render", ID: d.ID, State: "pending"}
	if d.Commit.ID != "" && !commitSHA.MatchString(d.Commit.ID) {
		return result, errors.New("render: invalid deployment commit SHA")
	}
	result.Revision = strings.ToLower(d.Commit.ID)
	switch d.Status {
	case "created", "queued", "build_in_progress", "pre_deploy_in_progress", "update_in_progress", "":
		// The initial acknowledgment may include just the ID.
	case "live":
		result.State = "live"
	case "build_failed", "pre_deploy_failed", "update_failed", "deactivated", "canceled":
		result.State = "failed"
	default:
		return result, errors.New("render: unknown deployment status")
	}
	return result, nil
}
