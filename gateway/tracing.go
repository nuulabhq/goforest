package gateway

import (
	"context"
	"math"
	"time"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/trace"
)

// Gateway operations recorded on llm spans (attribute "operation").
const (
	opChat   = "chat"
	opStream = "stream"
	opEmbed  = "embed"
)

// startAttempt starts the llm span of one provider attempt.
func (rm *RoutedModel) startAttempt(ctx context.Context, op string, input any, tgt target, attempt int, cooling bool) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) {
		return ctx, nil
	}
	attrs := map[string]any{
		trace.AttrProvider: tgt.provider,
		trace.AttrModel:    tgt.model,
		trace.AttrAttempt:  attempt,
		"byok":             tgt.isBYOK,
		"operation":        op,
		"model_spec":       rm.modelSpec,
	}
	if cooling {
		attrs["in_cooldown"] = true
	}
	return trace.Start(ctx, trace.KindLLM, tgt.provider+"/"+tgt.model, trace.WithAttrs(attrs), trace.WithInput(input))
}

// finishAttempt records an attempt's latency, usage, cost, error and the
// cooldown it triggered. Streams (deferUsage) are ended later by trackStream.
func (rm *RoutedModel) finishAttempt(span *trace.Span, tgt target, pc *ProviderConfig, err error, usage core.Usage, deferUsage bool, latencyMs float64) {
	if span == nil || deferUsage && err == nil {
		return
	}
	span.SetAttr(trace.AttrLatencyMs, latencyMs)
	if err != nil {
		span.SetAttr(trace.AttrError, err.Error())
		rm.gateway.mu.RLock()
		var until time.Time
		if st := rm.gateway.stats[tgt.provider]; st != nil {
			until = st.CooldownUntil
		}
		rm.gateway.mu.RUnlock()
		if !until.IsZero() {
			span.SetAttr("cooldown_until", until.UTC().Format(time.RFC3339Nano))
		}
		span.End(err)
		return
	}
	recordAttemptUsage(span, usage, pc.CostPer1K)
	span.End(nil)
}

// traceFailover records that the gateway moves from a failed attempt to the
// next candidate: an event on the failed attempt's span (before it ends) and
// one on the caller's span.
func (rm *RoutedModel) traceFailover(ctx context.Context, failed *trace.Span, from, to target, reason error) {
	if !trace.Enabled(ctx) {
		return
	}
	attrs := map[string]any{
		"from": from.provider + "/" + from.model,
		"to":   to.provider + "/" + to.model,
	}
	if reason != nil {
		attrs["reason"] = reason.Error()
	}
	failed.AddEvent("failover", attrs)
	trace.FromContext(ctx).AddEvent("gateway.failover", attrs)
}

// setResponse records a model response on the attempt span in ctx.
func setResponse(ctx context.Context, res *core.ModelResponse) {
	span := trace.FromContext(ctx)
	if span == nil || res == nil {
		return
	}
	span.SetOutput(res.Text)
	attrs := map[string]any{}
	if res.FinishReason != "" {
		attrs["finish_reason"] = res.FinishReason
	}
	if n := len(res.ToolCalls); n > 0 {
		names := make([]string, n)
		for i, tc := range res.ToolCalls {
			names[i] = tc.Name
		}
		attrs["tool_calls"] = names
	}
	if res.Model != "" {
		attrs["response_model"] = res.Model
	}
	if len(attrs) > 0 {
		span.SetAttrs(attrs)
	}
}

// A zero CostPer1K is the default for providers without configured pricing.
// Leave cost absent when an estimate is unavailable so budgets can detect it.
func recordAttemptUsage(span *trace.Span, usage core.Usage, costPer1K float64) {
	tokens := span.SetModelUsage(usage)
	if cost := float64(tokens) / 1000 * costPer1K; cost > 0 && !math.IsInf(cost, 0) {
		span.SetAttr(trace.AttrCostUSD, cost)
	}
}
