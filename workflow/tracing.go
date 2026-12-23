package workflow

import (
	"context"

	"github.com/nuulabhq/goforest/trace"
)

// startRunSpan starts the workflow span of one execution of a run. A run that
// is resumed (from persistence or a checkpoint) continues the trace of its
// first execution: its ids are kept on the State (TraceID / SpanID) and
// persisted with it.
func startRunSpan(ctx context.Context, wf *Workflow, state *State) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) {
		return ctx, nil
	}
	state.mu.RLock()
	attrs := map[string]any{
		trace.AttrRunID:    state.ID,
		trace.AttrWorkflow: wf.Name,
	}
	if wf.ID != "" {
		attrs[trace.AttrWorkflowID] = wf.ID
	}
	if wf.Version != "" {
		attrs["version"] = wf.Version
	}
	if state.CurrentStep > 0 {
		attrs["resumed_from_step"] = state.CurrentStep
	}
	if id, ok := state.Data["_cron_schedule_id"]; ok {
		attrs["trigger"] = "cron"
		attrs["cron_schedule_id"] = id
	}
	prevTrace, prevSpan := state.TraceID, state.SpanID
	input := copyAnyMap(state.Data)
	state.mu.RUnlock()

	opts := []trace.Option{trace.WithAttrs(attrs), trace.WithInput(input)}
	if prevTrace != "" {
		attrs["resumed"] = true
		opts = append(opts, trace.WithParent(prevTrace, prevSpan))
	}
	name := wf.Name
	if name == "" {
		name = wf.ID
	}
	ctx, span := trace.Start(ctx, trace.KindWorkflow, name, opts...)
	if prevTrace == "" {
		state.mu.Lock()
		state.TraceID, state.SpanID = span.IDs()
		state.mu.Unlock()
	}
	return ctx, span
}

// runStep executes one step inside a step span. Containers (If, Loop,
// Parallel) call it for their children, so nested steps nest in the trace.
// index is the position of a top-level step, or -1.
func runStep(ctx context.Context, step Step, state *State, index int) error {
	if !trace.Enabled(ctx) {
		return step.Execute(ctx, state)
	}
	attrs := map[string]any{
		trace.AttrRunID:    state.ID,
		trace.AttrStep:     step.Name(),
		trace.AttrStepType: string(step.Type()),
	}
	if index >= 0 {
		attrs[trace.AttrStepIndex] = index
	}
	ctx, span := trace.Start(ctx, trace.KindStep, step.Name(), trace.WithAttrs(attrs))
	err := step.Execute(ctx, state)
	span.End(err)
	return err
}

// event records an event on the span in ctx (nil-safe).
func event(ctx context.Context, name string, attrs map[string]any) {
	trace.FromContext(ctx).AddEvent(name, attrs)
}
