package toolhub

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nuulabhq/goforest/trace"
)

// startCallSpan starts the tool span of one hub call. remote marks calls made
// through Client (the server records its own span for the same call).
func startCallSpan(ctx context.Context, name string, args json.RawMessage, remote bool) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) {
		return ctx, nil
	}
	source, _, _ := strings.Cut(name, Separator)
	attrs := map[string]any{
		trace.AttrTool: name,
		"source":       source,
		"args_bytes":   len(args),
		"hub":          "toolhub",
	}
	if remote {
		attrs["remote"] = true
	}
	return trace.Start(ctx, trace.KindTool, name, trace.WithAttrs(attrs), trace.WithInput(args))
}

func endCallSpan(span *trace.Span, out json.RawMessage, err error) {
	if span == nil {
		return
	}
	span.SetAttr("output_bytes", len(out))
	span.SetOutput(out)
	span.End(err)
}

// startBatchSpan starts the span of one batch; each call inside it gets its
// own tool span (Hub.Call) as a child.
func startBatchSpan(ctx context.Context, req BatchRequest, remote bool) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) {
		return ctx, nil
	}
	tools := make([]string, len(req.Calls))
	argBytes := 0
	for i, c := range req.Calls {
		tools[i] = c.Tool
		argBytes += len(c.Args)
	}
	attrs := map[string]any{
		"calls":         len(req.Calls),
		"tools":         tools,
		"args_bytes":    argBytes,
		"concurrency":   req.Concurrency,
		"stop_on_error": req.StopOnError,
		"hub":           "toolhub",
	}
	if remote {
		attrs["remote"] = true
	}
	return trace.Start(ctx, trace.KindInternal, "toolhub.batch", trace.WithAttrs(attrs))
}

func endBatchSpan(span *trace.Span, res *BatchResult, err error) {
	if span == nil {
		return
	}
	if res != nil {
		ok, failed, skipped, truncated, outBytes := 0, 0, 0, 0, 0
		for _, r := range res.Results {
			outBytes += len(r.Output)
			switch {
			case r.OK:
				ok++
			case r.Skipped:
				skipped++
				span.AddEvent("skipped", map[string]any{"id": r.ID, trace.AttrTool: r.Tool, "reason": r.Error})
			default:
				failed++
			}
			if r.Truncated {
				truncated++
			}
		}
		span.SetAttrs(map[string]any{"ok": ok, "failed": failed, "skipped": skipped, "truncated": truncated, "output_bytes": outBytes})
		if err == nil && failed > 0 {
			span.EndStatus(trace.StatusError, "some batch calls failed")
			return
		}
	}
	span.End(err)
}
