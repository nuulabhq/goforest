package trace

import (
	"math"
	"regexp"
	"strings"
)

// MetadataOnly forwards both starting and finished spans through AIMetadataSpan.
// Use it around a MemoryStore or FileRecorder to avoid retaining request content
// in that recorder. Keep the original recorder to flush or close it. The wrapper
// has no effect on other recorders, and a nil destination disables forwarding.
func MetadataOnly(dst Recorder) Recorder {
	return metadataRecorder{dst}
}

type metadataRecorder struct{ dst Recorder }

func (r metadataRecorder) OnStart(s SpanData) {
	if r.dst != nil {
		r.dst.OnStart(AIMetadataSpan(s))
	}
}

func (r metadataRecorder) OnEnd(s SpanData) {
	if r.dst != nil {
		r.dst.OnEnd(AIMetadataSpan(s))
	}
}

// AIMetadataSpan builds a detached, content-free projection of a Forest span.
// It retains timing, identifiers, status, and recognized AI metrics. Only model
// calls carry usage and costs, since loops and steps can repeat their totals.
// Names of agents, models, providers, tools and evaluation variants must be
// non-sensitive identifiers. Never use user content or credentials as names.
// Raw span names, events, input, output and error details are discarded.
func AIMetadataSpan(s SpanData) SpanData {
	a := make(map[string]any)
	out := SpanData{
		TraceID: otlpID(s.TraceID, 32), SpanID: otlpID(s.SpanID, 16),
		Start: s.Start, End: s.End, DurationMs: s.DurationMs,
		Kind: KindInternal, Attrs: a,
	}
	if s.ParentID != "" {
		out.ParentID = otlpID(s.ParentID, 16)
	}
	switch s.Status {
	case StatusRunning, StatusOK, StatusError, StatusCancelled:
		out.Status = s.Status
	}
	switch s.Kind {
	case KindWorkflow, KindStep, KindJob, KindAgent, KindLLM, KindTool, KindHTTP, KindMission, KindStage:
		out.Kind = s.Kind
	}
	out.Name = string(out.Kind)
	identifier := func(key string) {
		if v, ok := s.Attrs[key].(string); ok && len(v) <= 128 && aiIdentifier.MatchString(v) && !strings.Contains(v, "//") {
			a[key] = v
		}
	}
	counts := func(keys ...string) {
		for _, k := range keys {
			switch v := s.Attrs[k].(type) {
			case int:
				if v >= 0 {
					a[k] = v
				}
			case int64:
				if v >= 0 {
					a[k] = v
				}
			case float64: // JSON-decoded spans
				if v >= 0 && v < 1<<63 && math.Trunc(v) == v {
					a[k] = int64(v)
				}
			}
		}
	}
	metric := func(key string, max float64) {
		var value float64
		switch v := s.Attrs[key].(type) {
		case float64:
			value = v
		case int:
			value = float64(v)
		case int64:
			value = float64(v)
		default:
			return
		}
		if value >= 0 && value <= max {
			a[key] = value
		}
	}
	alias := func(from string, to ...string) {
		if v, ok := a[from]; ok {
			for _, key := range to {
				a[key] = v
			}
		}
	}

	kind := "CHAIN"
	switch s.Kind {
	case KindAgent:
		out.Name, kind = "invoke_agent", "AGENT"
		counts("steps", "iterations", "tools", "tool_calls", "pending_approvals")
	case KindLLM:
		out.Name, kind = "chat", "LLM"
		a["operation"] = "chat"
		switch s.Attrs["operation"] {
		case "embed", "embeddings":
			out.Name, kind = "embeddings", "EMBEDDING"
			a["operation"] = "embeddings"
		case "stream":
			a["operation"] = "stream"
			a["gen_ai.request.stream"] = true
		}
		identifier(AttrProvider)
		identifier(AttrModel)
		identifier("response_model")
		counts(AttrAttempt, AttrTokensIn, AttrTokensOut, "tokens_total", AttrCacheReadTokens, AttrCacheWriteTokens, AttrReasoningTokens)
		metric(AttrCostUSD, math.MaxFloat64)
		metric(AttrLatencyMs, math.MaxFloat64)
		metric("ttft_ms", math.MaxFloat64)
		alias("ttft_ms", "gen_ai.latency.ttft_ms")
		alias(AttrProvider, "gen_ai.provider.name", "llm.provider")
		alias(AttrModel, "gen_ai.request.model")
		if kind == "EMBEDDING" {
			alias(AttrModel, "embedding.model_name")
		} else {
			alias(AttrModel, "llm.model_name")
		}
		alias("response_model", "gen_ai.response.model")
		alias(AttrTokensIn, "gen_ai.usage.input_tokens", "llm.token_count.prompt")
		alias(AttrTokensOut, "gen_ai.usage.output_tokens", "llm.token_count.completion")
		alias("tokens_total", "llm.token_count.total")
		alias(AttrCacheReadTokens, "gen_ai.usage.cache_read.input_tokens", "llm.token_count.prompt_details.cache_read")
		alias(AttrCacheWriteTokens, "gen_ai.usage.cache_creation.input_tokens", "llm.token_count.prompt_details.cache_write")
		alias(AttrReasoningTokens, "gen_ai.usage.reasoning.output_tokens", "llm.token_count.completion_details.reasoning")
		alias(AttrCostUSD, "gen_ai.usage.cost_usd", "llm.cost.total")
		switch reason, _ := s.Attrs["finish_reason"].(string); reason {
		case "stop", "length", "tool_calls", "content_filter", "end_turn", "max_tokens", "tool_use":
			a["finish_reason"] = reason
			a["gen_ai.response.finish_reasons"] = []string{reason}
		}
	case KindTool:
		kind, out.Name = "TOOL", "execute_tool"
		switch method, _ := s.Attrs["mcp.method"].(string); method {
		case "tools/call", "resources/read", "prompts/get":
			// Let collectors infer MCP from the method. An explicit TOOL
			// kind would override MCP, even on resource and prompt requests.
			out.Name = method
			a["mcp.method"], a["mcp.method.name"] = method, method
			if method == "tools/call" {
				identifier("mcp.name")
				alias("mcp.name", AttrTool, "tool.name", "mcp.tool.name", "gen_ai.tool.name")
			}
			return out
		}
		identifier(AttrTool)
		alias(AttrTool, "tool.name", "gen_ai.tool.name")
	case KindStep:
		counts(AttrStepIndex)
	case KindInternal:
		if s.Name == "eval.case" {
			out.Name, kind = "eval.case", "EVALUATOR"
			identifier("eval.variant")
			counts("eval.case_index", "eval.tokens")
			metric("eval.score", 1)
			metric("eval.min_score", 1)
			metric("eval.cost_usd", math.MaxFloat64)
		} else {
			counts("step_number", AttrIteration, "tool_calls", "pending_approvals")
		}
	}
	switch s.Kind {
	case KindAgent, KindInternal, KindLLM, KindTool:
		identifier(AttrAgentID)
		alias(AttrAgentID, "gen_ai.agent.name")
	}
	switch s.Kind {
	case KindAgent, KindLLM, KindTool:
		a["gen_ai.operation.name"] = out.Name
	}
	for _, k := range []string{AttrStepIndex, "step_number", AttrIteration} {
		if v, ok := a[k]; ok {
			a["gen_ai.agent.step_index"] = v
			break
		}
	}
	a["openinference.span.kind"] = kind
	return out
}

var aiIdentifier = regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.:/-]*$")
