package trajectdb

import (
	"context"

	"github.com/nuulabhq/goforest/mcp"
)

// RegisterMCPTools exposes only fixed, read-only metadata lookups in the given
// client's project. Use a reader key. Endpoints, SQL, project and credentials
// are never arguments to these tools.
func RegisterMCPTools(srv *mcp.Server, client *Client, opts ...mcp.ToolOption) {
	type recentInput struct {
		Limit int `json:"limit,omitempty" jsonschema:"Maximum traces (default 10 and maximum 100)"`
	}
	type traceInput struct {
		TraceID string `json:"trace_id" jsonschema:"32 lowercase hexadecimal characters from forest_traces_recent"`
	}
	type recentOutput struct {
		Traces []Summary `json:"traces"`
	}
	type scoreOutput struct {
		Scores []Score `json:"scores"`
	}
	options := append(append([]mcp.ToolOption{}, opts...), mcp.ReadOnly())
	mcp.AddTool(srv, "forest_traces_recent", "List recent traces, failures, token usage and costs for the configured TrajectDB project.", func(ctx context.Context, in recentInput) (recentOutput, error) {
		rows, err := client.Recent(ctx, in.Limit)
		return recentOutput{rows}, err
	}, options...)
	mcp.AddTool(srv, "forest_trace_show", "Read up to 200 spans with timing, usage and parent links. Check truncated before drawing conclusions.", func(ctx context.Context, in traceInput) (Trajectory, error) {
		return client.Trace(ctx, in.TraceID)
	}, options...)
	mcp.AddTool(srv, "forest_trace_scores", "Read up to 100 numeric programmatic grades on visible spans for this trace.", func(ctx context.Context, in traceInput) (scoreOutput, error) {
		rows, err := client.Scores(ctx, in.TraceID)
		return scoreOutput{rows}, err
	}, options...)
}
