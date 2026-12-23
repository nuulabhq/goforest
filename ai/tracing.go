package ai

import (
	"context"
	"fmt"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/trace"
)

// startLoopSpan starts the agent span of one GenerateText / StreamText /
// ToolLoopAgent run.
func (a *ToolLoopAgent) startLoopSpan(ctx context.Context, history []core.ChatMessage, prev *ToolLoopResult, streaming bool) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) {
		return ctx, nil
	}
	name, mode := "ai.generate", "generate"
	if streaming {
		name, mode = "ai.stream", "stream"
	}
	attrs := map[string]any{trace.AttrAgentID: name, "mode": mode}
	if a.cfg.Tools != nil {
		attrs["tools"] = len(a.cfg.Tools.List())
	}
	if a.cfg.Output != nil {
		attrs["output"] = string(a.cfg.Output.Kind)
	}
	if prev != nil {
		attrs["resumed"] = true
	}
	var input any
	if n := len(history); n > 0 {
		input = history[n-1].Content
	}
	return trace.Start(ctx, trace.KindAgent, name, trace.WithAttrs(attrs), trace.WithInput(input))
}

func endLoopSpan(span *trace.Span, res *ToolLoopResult, err error) {
	if span == nil {
		return
	}
	if res != nil {
		span.SetUsage(res.Usage.InputTokens, res.Usage.OutputTokens, res.Usage.TotalTokens)
		span.SetAttrs(map[string]any{"steps": len(res.Steps), "stopped_by": res.StoppedBy, "finish_reason": res.FinishReason})
		if len(res.PendingApprovals) > 0 {
			span.SetAttr("pending_approvals", len(res.PendingApprovals))
		}
		span.SetOutput(res.Text)
	}
	span.End(err)
}

// startStepSpan starts the span of one model + tool round trip.
func startStepSpan(ctx context.Context, n int) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) {
		return ctx, nil
	}
	return trace.Start(ctx, trace.KindInternal, fmt.Sprintf("ai.step %d", n), trace.WithAttrs(map[string]any{"step_number": n}))
}

func endStepSpan(span *trace.Span, step StepResult, pending int) {
	if span == nil {
		return
	}
	span.SetUsage(step.Usage.InputTokens, step.Usage.OutputTokens, step.Usage.TotalTokens)
	span.SetAttrs(map[string]any{"tool_calls": len(step.ToolCalls), "finish_reason": step.FinishReason})
	if pending > 0 {
		span.SetAttr("pending_approvals", pending)
	}
	span.End(nil)
}

// startModelSpan wraps one model call in an llm span, unless the model
// records its own (the gateway records one per provider attempt).
func startModelSpan(ctx context.Context, model core.LLM, req core.ModelRequest, streaming bool) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) || trace.TracesLLM(model) {
		return ctx, nil
	}
	var input any
	if n := len(req.Messages); n > 0 {
		input = req.Messages[n-1].Content
	}
	return trace.StartLLM(ctx, model, "llm", trace.WithAttrs(map[string]any{
		"client":    fmt.Sprintf("%T", model),
		"operation": map[bool]string{true: "stream", false: "chat"}[streaming],
		"messages":  len(req.Messages),
		"tools":     len(req.Tools),
	}), trace.WithInput(input))
}

func endModelSpan(span *trace.Span, resp *core.ModelResponse, err error) {
	if span == nil {
		return
	}
	if resp != nil {
		span.SetUsage(resp.Usage.InputTokens, resp.Usage.OutputTokens, resp.Usage.TotalTokens)
		attrs := map[string]any{"finish_reason": resp.FinishReason}
		if resp.Provider != "" {
			attrs[trace.AttrProvider] = resp.Provider
		}
		if resp.Model != "" {
			attrs[trace.AttrModel] = resp.Model
		}
		if n := len(resp.ToolCalls); n > 0 {
			names := make([]string, n)
			for i, tc := range resp.ToolCalls {
				names[i] = tc.Name
			}
			attrs["tool_calls"] = names
		}
		span.SetAttrs(attrs)
		span.SetOutput(resp.Text)
	}
	span.End(err)
}

func startToolSpan(ctx context.Context, tc core.ToolCall) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) {
		return ctx, nil
	}
	return trace.Start(ctx, trace.KindTool, tc.Name, trace.WithAttrs(map[string]any{
		trace.AttrTool: tc.Name, "tool_call_id": tc.ID,
	}), trace.WithInput(tc.Arguments))
}

func startEmbedSpan(ctx context.Context, model core.Embedder, n int, query bool) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) || trace.TracesLLM(model) {
		return ctx, nil
	}
	return trace.StartLLM(ctx, model, "embed", trace.WithAttrs(map[string]any{
		"client": fmt.Sprintf("%T", model), "operation": "embed", "inputs": n, "query": query,
	}))
}

func endEmbedSpan(span *trace.Span, usage core.Usage, model, provider string, err error) {
	if span == nil {
		return
	}
	if usage.TotalTokens > 0 || usage.InputTokens > 0 {
		span.SetUsage(usage.InputTokens, usage.OutputTokens, usage.TotalTokens)
	}
	if model != "" {
		span.SetAttr(trace.AttrModel, model)
	}
	if provider != "" {
		span.SetAttr(trace.AttrProvider, provider)
	}
	span.End(err)
}
