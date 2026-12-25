package trace

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/core"
)

func TestReportedModelUsage(t *testing.T) {
	ctx := WithRecorder(t.Context(), NewMemoryStore(10))
	for _, tc := range []struct {
		name  string
		u     core.Usage
		total int
	}{
		{"missing", core.Usage{}, 0},
		{"breakdown only", core.Usage{CacheReadTokens: 3}, 0},
		{"negative", core.Usage{InputTokens: -1, OutputTokens: 10}, 0},
		{"overflow", core.Usage{InputTokens: math.MaxInt, OutputTokens: 1}, 0},
		{"inconsistent", core.Usage{InputTokens: 4, OutputTokens: 3, TotalTokens: 2}, 0},
		{"only total", core.Usage{TotalTokens: 10}, 10},
		{"components", core.Usage{InputTokens: 4, OutputTokens: 3}, 7},
		{"embedding", core.Usage{InputTokens: 4}, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, span := Start(ctx, KindLLM, "model")
			if total := span.SetModelUsage(tc.u); total != tc.total {
				t.Fatalf("got %d tokens, want %d", total, tc.total)
			}
			span.End(nil)
			a := AIMetadataSpan(span.Snapshot()).Attrs
			if tc.total == 0 && a["tokens_total"] != nil || tc.total > 0 && a["tokens_total"] != tc.total {
				t.Errorf("unexpected total: %v", a)
			}
			if (tc.total == 0 || (tc.u.InputTokens == 0 && tc.u.OutputTokens == 0)) && (a[AttrTokensIn] != nil || a[AttrTokensOut] != nil) {
				t.Errorf("invented token breakdown: %v", a)
			}
			if tc.u.CacheReadTokens > 0 && a[AttrCacheReadTokens] != tc.u.CacheReadTokens {
				t.Errorf("missing reported details: %v", a)
			}
		})
	}
	_, measured := Start(ctx, KindLLM, "measured")
	measured.SetUsage(0, 0, 0)
	measured.SetAttr(AttrCostUSD, 0)
	measured.End(nil)
	if a := AIMetadataSpan(measured.Snapshot()).Attrs; a[AttrTokensIn] != 0 || a[AttrTokensOut] != 0 || a[AttrCostUSD] != 0.0 {
		t.Errorf("lost explicitly measured zero: %v", a)
	}
}

func aiTestSpan() SpanData {
	now := time.Now()
	return SpanData{
		TraceID: "private-trace", SpanID: "private-child", ParentID: "private-parent",
		Name: "private name", Kind: KindLLM, Status: StatusError,
		Start: now, End: now.Add(time.Second), DurationMs: 1000,
		Input: "private prompt", Output: "private response", Error: "private details",
		Events: []Event{{Name: "private message", Attrs: map[string]any{"a": "private"}}},
		Attrs: map[string]any{
			AttrModel: "models/model-1.0:latest", AttrProvider: "example", "operation": "stream",
			AttrTokensIn: 11, AttrTokensOut: 5, "tokens_total": 16,
			AttrCacheReadTokens: 4, AttrCacheWriteTokens: 3, AttrReasoningTokens: 2, AttrCostUSD: 0.25,
			"response_model": "model-1.0", "ttft_ms": 1.25, "finish_reason": "tool_calls",
			"gen_ai.operation.name": "private override", "gen_ai.input.messages": []string{"private"},
			"gen_ai.usage.cost_usd": 42.0, "llm.model_name": "private spoof",
			AttrError: "private error", "private": map[string]any{"data": "private"},
		},
	}
}

// Inspect the final wire aliases as well as the original Forest keys.
func wireAttrs(t *testing.T, s SpanData) map[string]any {
	t.Helper()
	wire := encodeSpan(s)
	b, err := json.Marshal(wire)
	if err != nil || strings.Contains(string(b), "private") {
		t.Fatalf("sensitive or invalid wire payload %s: %v", b, err)
	}
	out := make(map[string]any)
	for _, attr := range wire["attributes"].([]map[string]any) {
		k := attr["key"].(string)
		if _, found := out[k]; found {
			t.Fatalf("duplicate OTLP key %q", k)
		}
		for _, v := range attr["value"].(map[string]any) {
			out[k] = v
		}
	}
	return out
}

func TestAIMetadataSpan(t *testing.T) {
	raw := aiTestSpan()
	s := AIMetadataSpan(raw)
	if again := AIMetadataSpan(s); !reflect.DeepEqual(again, s) {
		t.Fatalf("re-exporting a saved projection lost metadata: %+v", again)
	}
	b, err := json.Marshal(s)
	if err != nil || strings.Contains(string(b), "private") || len(s.Events) != 0 {
		t.Fatalf("projection contains raw data %s: %v", b, err)
	}
	if s.Name != "chat" || s.Kind != KindLLM || s.Status != StatusError || s.Start != raw.Start || s.End != raw.End || s.DurationMs != 1000 {
		t.Fatalf("lost timing or status %+v", s)
	}
	if raw.Input == "" || raw.Attrs["gen_ai.usage.cost_usd"] != 42.0 {
		t.Fatal("projection mutated the original span")
	}
	parent := AIMetadataSpan(SpanData{Kind: KindAgent, SpanID: raw.ParentID, TraceID: raw.TraceID})
	if parent.SpanID != s.ParentID || parent.TraceID != s.TraceID || parent.ParentID != "" || !isHexID(s.TraceID, 32) || !isHexID(s.SpanID, 16) {
		t.Fatal("OTLP projection broke the trace hierarchy")
	}
	raw.Attrs[AttrModel] = "private mutation"
	a := wireAttrs(t, s)
	for key, want := range map[string]any{
		"openinference.span.kind": "LLM", "gen_ai.operation.name": "chat", "gen_ai.request.stream": true,
		"gen_ai.provider.name": "example", "gen_ai.request.model": "models/model-1.0:latest",
		"gen_ai.response.model": "model-1.0", "llm.provider": "example", "llm.model_name": "models/model-1.0:latest",
		"gen_ai.usage.input_tokens": "11", "gen_ai.usage.output_tokens": "5", "llm.token_count.total": "16",
		"gen_ai.usage.cache_read.input_tokens": "4", "gen_ai.usage.cache_creation.input_tokens": "3",
		"gen_ai.usage.reasoning.output_tokens": "2", "gen_ai.usage.cost_usd": 0.25,
		"llm.cost.total": 0.25, "gen_ai.latency.ttft_ms": 1.25,
	} {
		if a[key] != want {
			t.Errorf("%s = %v, want %v", key, a[key], want)
		}
	}
}

func TestAIMetadataOperations(t *testing.T) {
	for _, tc := range []struct {
		kind  Kind
		name  string
		attrs map[string]any
		want  map[string]any
	}{
		{KindAgent, "private", map[string]any{AttrAgentID: "planner"}, map[string]any{
			"gen_ai.operation.name": "invoke_agent", "gen_ai.agent.name": "planner", "openinference.span.kind": "AGENT"}},
		{KindLLM, "private", map[string]any{"operation": "embed", AttrModel: "vector"}, map[string]any{
			"gen_ai.operation.name": "embeddings", "embedding.model_name": "vector", "openinference.span.kind": "EMBEDDING"}},
		{KindTool, "private", map[string]any{AttrTool: "get_weather"}, map[string]any{
			"gen_ai.operation.name": "execute_tool", "gen_ai.tool.name": "get_weather", "openinference.span.kind": "TOOL"}},
		{KindTool, "private", map[string]any{"mcp.method": "tools/call", "mcp.name": "get_weather", "mcp.user_id": "private"}, map[string]any{
			"mcp.method.name": "tools/call", "gen_ai.tool.name": "get_weather", "openinference.span.kind": nil, "gen_ai.operation.name": nil}},
		{KindTool, "private", map[string]any{"mcp.method": "resources/read", "mcp.name": "private", "mcp.uri": "private"}, map[string]any{
			"mcp.method.name": "resources/read", "gen_ai.tool.name": nil, "gen_ai.operation.name": nil}},
		{KindInternal, "private", map[string]any{"step_number": float64(3)}, map[string]any{"gen_ai.agent.step_index": "3"}},
		{KindInternal, "eval.case", map[string]any{"eval.variant": "model-a", "eval.score": 0.8, "eval.min_score": 0.7,
			"eval.case_index": 1, "eval.cost_usd": 0.4, "eval.tokens": 23, "eval.grader": "private"}, map[string]any{
			"eval.variant": "model-a", "eval.score": 0.8, "eval.min_score": 0.7, "eval.case_index": "1", "eval.cost_usd": 0.4, "eval.tokens": "23",
			"openinference.span.kind": "EVALUATOR"}},
	} {
		raw := aiTestSpan()
		raw.Kind, raw.Name = tc.kind, tc.name
		for key, v := range tc.attrs {
			raw.Attrs[key] = v
		}
		a := wireAttrs(t, AIMetadataSpan(raw))
		for k, v := range tc.want {
			if a[k] != v {
				t.Errorf("%s %s = %v, want %v", tc.kind, k, a[k], v)
			}
		}
		if tc.kind != KindLLM && (a["gen_ai.usage.input_tokens"] != nil || a["llm.cost.total"] != nil || a[AttrCostUSD] != nil || a["tokens_total"] != nil) {
			t.Errorf("duplicate metrics on %s %v", tc.kind, a)
		}
	}
}

func TestAIMetadataRejectsInvalidFields(t *testing.T) {
	raw := aiTestSpan()
	raw.Attrs = map[string]any{
		AttrTokensIn: "private", AttrTokensOut: -1, "tokens_total": 10.4, AttrCostUSD: math.NaN(),
		AttrModel: "https://private", AttrProvider: "private@example.test", AttrAgentID: strings.Repeat("a", 129),
		"finish_reason": "private", "operation": []any{"private"}, "ttft_ms": math.Inf(1),
	}
	s := AIMetadataSpan(raw)
	for key := range raw.Attrs {
		if key != "operation" && s.Attrs[key] != nil {
			t.Errorf("invalid attribute survived: %s", key)
		}
	}
	wireAttrs(t, s)
	raw.Kind, raw.Status = "private", "private"
	s = AIMetadataSpan(raw)
	if s.Kind != KindInternal || s.Status != "" || s.Name != "internal" {
		t.Fatalf("untrusted enum survived %+v", s)
	}
}
