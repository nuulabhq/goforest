package trace

import "context"

// SelfTracer is implemented by model clients that record their own llm spans
// (gateway.RoutedModel records one per provider attempt). Code calling a
// model through an interface wraps the call in an llm span only when the
// client does not trace itself, so a call is never counted twice.
type SelfTracer interface {
	TracesLLMCalls() bool
}

// TracesLLM reports whether client records its own llm spans.
func TracesLLM(client any) bool {
	st, ok := client.(SelfTracer)
	return ok && st.TracesLLMCalls()
}

// StartLLM starts an llm span for one call to client, or returns ctx and a nil
// span when tracing is off or client is a SelfTracer.
func StartLLM(ctx context.Context, client any, name string, opts ...Option) (context.Context, *Span) {
	if !Enabled(ctx) || TracesLLM(client) {
		return ctx, nil
	}
	return Start(ctx, KindLLM, name, opts...)
}

// SetUsage records token usage on an llm span (tokens_in, tokens_out and,
// when total > 0, tokens_total).
func (s *Span) SetUsage(in, out, total int) {
	if s == nil {
		return
	}
	attrs := map[string]any{AttrTokensIn: in, AttrTokensOut: out}
	if total <= 0 {
		total = in + out
	}
	if total > 0 {
		attrs["tokens_total"] = total
	}
	s.SetAttrs(attrs)
}
