package codemode

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nuulabhq/goforest/mcp/toolhub"
	"github.com/nuulabhq/goforest/trace"
)

// startRunSpan starts the span of one script run. Tool calls the script makes
// (call, parallel, tools.<source>.<tool>) become child tool / batch spans.
func startRunSpan(ctx context.Context, code string, args json.RawMessage, timeout time.Duration, maxCalls int) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) {
		return ctx, nil
	}
	return trace.Start(ctx, trace.KindTool, "codemode.run", trace.WithAttrs(map[string]any{
		trace.AttrTool: "codemode.run",
		"code_bytes":   len(code),
		"args_bytes":   len(args),
		"timeout_ms":   timeout.Milliseconds(),
		"max_calls":    maxCalls,
	}), trace.WithInput(code))
}

// endRunSpan records the outcome. A script failure (exception, timeout,
// budget) is an error span even though Run returns it in RunResult.Error.
func endRunSpan(span *trace.Span, res *toolhub.RunResult) {
	if span == nil {
		return
	}
	span.SetAttrs(map[string]any{
		"calls":        res.Calls,
		"logs":         len(res.Logs),
		"result_bytes": len(res.Result),
		"truncated":    res.Truncated,
	})
	span.SetOutput(res.Result)
	if res.Error != "" {
		span.EndStatus(trace.StatusError, res.Error)
		return
	}
	span.End(nil)
}
