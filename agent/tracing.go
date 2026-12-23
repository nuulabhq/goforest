package agent

import (
	"context"
	"fmt"
	"sort"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/trace"
)

// startRunSpan starts the agent span of one Run.
func (a *Agent) startRunSpan(ctx context.Context, task string) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) {
		return ctx, nil
	}
	return trace.Start(ctx, trace.KindAgent, a.ID(), trace.WithAttrs(map[string]any{
		trace.AttrAgentID: a.ID(),
		"max_iterations":  a.config.MaxIterations,
		"tools":           len(a.tools.List()),
	}), trace.WithInput(task))
}

func endRunSpan(span *trace.Span, result *RunResult, err error) {
	if span == nil {
		return
	}
	span.SetAttrs(map[string]any{"iterations": result.Iterations, "tool_calls": len(result.ToolCalls)})
	span.SetOutput(result.Output)
	span.End(err)
}

// startIteration starts the span of one think/act cycle. Thoughts, parse
// errors and the final answer are recorded as its events; the LLM call and
// tool call of the cycle are its children.
func (a *Agent) startIteration(ctx context.Context, n int) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) {
		return ctx, nil
	}
	return trace.Start(ctx, trace.KindInternal, fmt.Sprintf("iteration %d", n), trace.WithAttrs(map[string]any{
		trace.AttrAgentID:   a.ID(),
		trace.AttrIteration: n,
	}))
}

func endIteration(span *trace.Span, res StepResult, err error) {
	if span == nil {
		return
	}
	if res.IsFinal {
		span.AddEvent("final_answer", nil)
		span.SetOutput(res.Observation)
	}
	if err == nil && res.Error != nil {
		span.SetAttr(trace.AttrError, res.Error.Error()) // recoverable: the agent self-corrects
	}
	span.End(err)
}

// startLLMSpan wraps one model call, unless the LLM records its own spans.
func (a *Agent) startLLMSpan(ctx context.Context, msgs []core.Message, rs *runState) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) || trace.TracesLLM(a.llm) {
		return ctx, nil
	}
	var last string
	if len(msgs) > 0 {
		last = msgs[len(msgs)-1].Content
	}
	return trace.StartLLM(ctx, a.llm, "llm", trace.WithAttrs(map[string]any{
		trace.AttrAgentID: a.ID(),
		"client":          fmt.Sprintf("%T", a.llm),
		"messages":        len(msgs),
		"stream":          a.config.StreamTokens && rs != nil && rs.onEvent != nil,
	}), trace.WithInput(last))
}

func (a *Agent) startToolSpan(ctx context.Context, action AgentAction) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) {
		return ctx, nil
	}
	return trace.Start(ctx, trace.KindTool, action.Action, trace.WithAttrs(map[string]any{
		trace.AttrTool:    action.Action,
		trace.AttrAgentID: a.ID(),
	}), trace.WithInput(action.ActionInput))
}

// startGroupSpan starts the span of a multi-agent construct (supervisor,
// team, pipeline).
func startGroupSpan(ctx context.Context, name string, members []string, task string) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) {
		return ctx, nil
	}
	sorted := append([]string(nil), members...)
	sort.Strings(sorted)
	return trace.Start(ctx, trace.KindAgent, name, trace.WithAttrs(map[string]any{
		trace.AttrAgentID: name,
		"members":         sorted,
	}), trace.WithInput(task))
}
