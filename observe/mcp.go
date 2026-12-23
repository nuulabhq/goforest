package observe

import (
	"context"
	"fmt"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mcp"
)

// RegisterMCPTools exposes Forest Observe's 3-zoom telemetry (analytics,
// per-operation breakdown, trace waterfall, recent errors, and module graph)
// as read-only MCP tools on srv so AI agents (Claude Code, Cursor, IDE agents)
// can diagnose production regressions directly (NestJS Observe MCP equivalent).
func RegisterMCPTools(srv *mcp.Server, collector *Collector, app *forest.App, opts ...mcp.ToolOption) {
	if srv == nil || collector == nil {
		return
	}
	baseOpts := append([]mcp.ToolOption{mcp.ReadOnly()}, opts...)

	mcp.AddTool(srv, "observe_analytics", "List all operations with request count, error rate, and p50/p95/p99 latency",
		func(_ context.Context, _ struct{}) (map[string]any, error) {
			ops := collector.Analytics()
			return map[string]any{"operations": ops, "count": len(ops)}, nil
		},
		append([]mcp.ToolOption{mcp.Title("Observe Analytics")}, baseOpts...)...,
	)

	mcp.AddTool(srv, "observe_operation", "Get detailed metrics, recent executions, and errors for one named operation",
		func(_ context.Context, in struct {
			Name string `json:"name" jsonschema:"Operation name (e.g. GET /api/orders)"`
		}) (*OperationDetail, error) {
			det, ok := collector.Operation(in.Name)
			if !ok {
				return nil, fmt.Errorf("observe: operation %q not found", in.Name)
			}
			return det, nil
		},
		append([]mcp.ToolOption{mcp.Title("Observe Operation Details")}, baseOpts...)...,
	)

	mcp.AddTool(srv, "observe_trace", "Inspect the full span waterfall for a single trace ID",
		func(_ context.Context, in struct {
			TraceID string `json:"trace_id" jsonschema:"32-char hex trace ID"`
		}) (*ExecutionDetail, error) {
			det, ok := collector.Execution(in.TraceID)
			if !ok {
				return nil, fmt.Errorf("observe: trace %q not found", in.TraceID)
			}
			return det, nil
		},
		append([]mcp.ToolOption{mcp.Title("Observe Trace Waterfall")}, baseOpts...)...,
	)

	mcp.AddTool(srv, "observe_errors", "List recent failed executions and error summaries",
		func(_ context.Context, _ struct{}) (map[string]any, error) {
			errs := collector.RecentErrors()
			return map[string]any{"errors": errs, "count": len(errs)}, nil
		},
		append([]mcp.ToolOption{mcp.Title("Observe Recent Errors")}, baseOpts...)...,
	)

	if app != nil {
		mcp.AddTool(srv, "observe_graph", "Inspect the Forest application module, provider, and route dependency graph",
			func(_ context.Context, _ struct{}) (any, error) {
				return app.Graph(), nil
			},
			append([]mcp.ToolOption{mcp.Title("Observe Application Graph")}, baseOpts...)...,
		)
	}
}
