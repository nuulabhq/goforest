package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
)

const railwayAPI = "https://backboard.railway.com/graphql/v2"

type railwayReply struct {
	Errors []struct{}
	Data   struct {
		ServiceInstanceDeployV2 string
		Deployment              struct {
			ID, Status, ServiceID, EnvironmentID string
			DeploymentStopped                    bool
			Meta                                 struct{ CommitHash string }
		}
	}
}

func railwayQuery(ctx context.Context, client *http.Client, query string, vars map[string]string) (railwayReply, error) {
	raw, err := webRequest(ctx, client, "railway", http.MethodPost, railwayAPI, map[string]any{
		"query": query, "variables": vars,
	})
	if err != nil {
		return railwayReply{}, err
	}
	var reply railwayReply
	if json.Unmarshal(raw, &reply) != nil {
		return railwayReply{}, errors.New("railway: invalid GraphQL response")
	}
	// GraphQL can return partial data together with errors and HTTP 200.
	if len(reply.Errors) > 0 {
		return railwayReply{}, errors.New("railway: GraphQL request failed, check the token scope, service, environment and pushed commit")
	}
	return reply, nil
}

func submitRailway(ctx context.Context, client *http.Client, t Target, revision string) (Result, error) {
	// Omitting commitSha can redeploy the old revision of a connected service.
	const mutation = `mutation Deploy($serviceId: String!, $environmentId: String!, $commitSha: String!) {
		serviceInstanceDeployV2(serviceId: $serviceId, environmentId: $environmentId, commitSha: $commitSha)
	}`
	reply, err := railwayQuery(ctx, client, mutation, map[string]string{
		"serviceId": t.Service, "environmentId": t.Environment, "commitSha": revision,
	})
	if err != nil {
		return Result{}, err
	}
	id := reply.Data.ServiceInstanceDeployV2
	if !webID.MatchString(id) {
		return Result{}, errors.New("railway: missing or invalid deployment ID, check deployment history before retrying")
	}
	return Result{Provider: t.Provider, ID: id, State: "pending", Revision: revision}, nil
}

func statusRailway(ctx context.Context, client *http.Client, t Target, id string) (Result, error) {
	const query = `query Deployment($id: String!) {
		deployment(id: $id) { id serviceId environmentId status deploymentStopped meta }
	}`
	reply, err := railwayQuery(ctx, client, query, map[string]string{"id": id})
	if err != nil {
		return Result{}, err
	}
	d := reply.Data.Deployment
	if d.ID != id || d.ServiceID != t.Service || d.EnvironmentID != t.Environment {
		return Result{}, errors.New("railway: deployment missing or does not match the target service and environment")
	}
	if d.Meta.CommitHash != "" && !commitSHA.MatchString(d.Meta.CommitHash) {
		return Result{}, errors.New("railway: invalid deployment commit SHA")
	}
	result := Result{Provider: t.Provider, ID: id, Revision: strings.ToLower(d.Meta.CommitHash)}
	switch d.Status {
	case "BUILDING", "DEPLOYING", "INITIALIZING", "QUEUED", "WAITING", "NEEDS_APPROVAL":
		result.State = "pending"
	case "SUCCESS":
		result.State = "live"
		if d.DeploymentStopped {
			result.State = "failed"
		}
	case "SLEEPING":
		result.State = "live" // Railway wakes a sleeping deployment on request.
	case "CRASHED", "FAILED", "REMOVED", "REMOVING", "SKIPPED", "CANCELED", "CANCELLED":
		result.State = "failed"
	default:
		return Result{}, errors.New("railway: unknown deployment status")
	}
	return result, nil
}
