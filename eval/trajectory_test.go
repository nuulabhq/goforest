package eval_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/eval"
	"github.com/nuulabhq/goforest/tools"
	"github.com/nuulabhq/goforest/trace"
)

func TestRecordedAgentTrajectory(t *testing.T) {
	store := trace.NewMemoryStore(1)
	ctx, root := trace.Start(trace.WithRecorder(t.Context(), store), trace.KindHTTP, "private-request")
	registry := tools.NewRegistry()
	executions := 0
	for _, name := range []string{"lookup", "send"} {
		err := registry.Register(tools.Build(name).Description("offline tool").
			Handler(func(context.Context, string) (string, error) {
				executions++
				return "private-tool-output", nil
			}).Create())
		if err != nil {
			t.Fatal(err)
		}
	}
	usage := core.Usage{InputTokens: 8, OutputTokens: 2, TotalTokens: 10}
	model := ai.NewFakeModel().
		RespondToolCall("c1", "lookup", map[string]string{"id": "private-argument"}, usage).
		RespondToolCall("c2", "send", nil, usage).
		RespondText("private-answer", usage)
	_, err := ai.GenerateText(ctx, ai.GenerateTextRequest{Model: model, Tools: registry, Prompt: "private-prompt"})
	root.End(err)
	if err != nil {
		t.Fatal(err)
	}
	spans, ok := store.Trace(root.TraceID)
	if !ok {
		t.Fatal("no trace")
	}
	// Replay a stored JSON trace in reverse order, preserving the input for the
	// next policy run. Neither the models nor the tools may run again.
	raw, err := json.Marshal(spans)
	if err != nil {
		t.Fatal(err)
	}
	var restored []trace.SpanData
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	slices.Reverse(restored)
	first := restored[0].SpanID
	policy := eval.TrajectoryPolicy{
		RequiredTools: []string{"lookup", "send"}, ForbiddenTools: []string{"delete"},
		FailOnToolError: true, MaxModelCalls: 3, MaxTokens: 30,
	}
	r, err := eval.EvaluateTrajectory(restored, policy)
	if err != nil || !r.Passed || r.Score != 1 || r.ModelCalls != 3 || r.Tokens != 30 ||
		r.TraceID != root.TraceID || r.RootSpanID != root.SpanID || !slices.Equal(r.Tools, policy.RequiredTools) {
		t.Fatalf("correct trajectory: %+v, %v", r, err)
	}
	projected := make([]trace.SpanData, len(restored))
	for i, s := range restored {
		projected[i] = trace.AIMetadataSpan(s)
	}
	if clean, err := eval.EvaluateTrajectory(projected, policy); err != nil ||
		!slices.Equal(clean.Tools, r.Tools) || clean.Score != r.Score || clean.Tokens != r.Tokens {
		t.Fatalf("metadata and raw trace scored differently: %+v, %v", clean, err)
	}
	policy.RequiredTools = []string{"send", "lookup"}
	policy.ForbiddenTools = []string{"send"}
	policy.MaxModelCalls, policy.MaxTokens, policy.MaxCostUSD = 2, 29, 0.5
	r, err = eval.EvaluateTrajectory(restored, policy)
	if !errors.Is(err, eval.ErrTrajectoryFailed) || r.Passed || r.Score != 2.0/7 || len(r.Failures) != 5 || r.MissingCost != 3 {
		t.Fatalf("expected five policy failures: %+v, %v", r, err)
	}
	report, marshalErr := json.Marshal(r)
	if marshalErr != nil || strings.Contains(string(report)+err.Error(), "private-") {
		t.Fatal("report should contain only metadata")
	}
	if executions != 2 || model.CallCount() != 3 || first != restored[0].SpanID {
		t.Fatal("evaluation changed the trace or executed a recorded action")
	}
}

func TestTrajectoryDetectsAttemptedAndFailedCalls(t *testing.T) {
	store := trace.NewMemoryStore(1)
	ctx, root := trace.Start(trace.WithRecorder(t.Context(), store), trace.KindAgent, "agent")
	for _, err := range []error{errors.New("private-failure"), context.Canceled, nil} {
		_, tool := trace.Start(ctx, trace.KindTool, "lookup")
		tool.End(err)
	}
	_, read := trace.Start(ctx, trace.KindTool, "private-resource", trace.WithAttrs(map[string]any{"mcp.method": "resources/read"}))
	read.End(nil)
	_, call := trace.Start(ctx, trace.KindTool, "private-mcp", trace.WithAttrs(map[string]any{"mcp.method": "tools/call", "mcp.name": "send"}))
	call.End(errors.New("private-failure"))
	root.End(nil)
	spans, _ := store.Trace(root.TraceID)
	r, err := eval.EvaluateTrajectory(spans, eval.TrajectoryPolicy{
		RequiredTools: []string{"lookup", "lookup"}, ForbiddenTools: []string{"send"}, FailOnToolError: true,
	})
	if !errors.Is(err, eval.ErrTrajectoryFailed) || len(r.Failures) != 3 || len(r.Tools) != 4 ||
		!slices.Equal(r.FailedTools, []string{"lookup", "lookup", "send"}) || strings.Contains(err.Error(), "private-") {
		t.Fatal(r, err)
	}
	// A recovered tool failure is allowed when the policy only needs a
	// subsequent successful lookup.
	r, err = eval.EvaluateTrajectory(spans, eval.TrajectoryPolicy{RequiredTools: []string{"lookup"}})
	if err != nil || !r.Passed {
		t.Fatal(r, err)
	}
}

func trajectory() []trace.SpanData {
	now := time.Unix(1, 0)
	base := trace.SpanData{TraceID: "run", SpanID: "root", Kind: trace.KindAgent,
		Start: now, End: now.Add(3 * time.Second), Status: trace.StatusOK,
		Attrs: map[string]any{"tokens_total": 20, trace.AttrCostUSD: 0.5},
	}
	a, b := base, base
	a.Kind, a.SpanID, a.ParentID = trace.KindLLM, "attempt1", base.SpanID
	a.Attrs = map[string]any{trace.AttrTokensIn: 7, trace.AttrTokensOut: 2, trace.AttrCostUSD: 0.25}
	b.Kind, b.SpanID, b.ParentID = trace.KindLLM, "attempt2", base.SpanID
	b.Attrs = map[string]any{"tokens_total": json.Number("11"), trace.AttrCostUSD: 0.25}
	return []trace.SpanData{base, a, b}
}

func TestTrajectoryUsage(t *testing.T) {
	spans := trajectory()
	policy := eval.TrajectoryPolicy{MaxTokens: 20, MaxCostUSD: 0.5}
	r, err := eval.EvaluateTrajectory(spans, policy)
	if err != nil || r.Tokens != 20 || r.CostUSD != 0.5 || !r.Passed {
		t.Fatal(r, err)
	}
	policy.MaxCostUSD = 0.49
	r, err = eval.EvaluateTrajectory(spans, policy)
	if !errors.Is(err, eval.ErrTrajectoryFailed) || r.Passed || len(r.Failures) != 1 {
		t.Fatal(r, err)
	}
	spans[2].Attrs = nil
	r, err = eval.EvaluateTrajectory(spans, policy)
	if !errors.Is(err, eval.ErrTrajectoryFailed) || r.MissingTokens != 1 || r.MissingCost != 1 || len(r.Failures) != 2 {
		t.Fatal(r, err)
	}
	spans[0].Status = trace.StatusError
	r, err = eval.EvaluateTrajectory(spans, eval.TrajectoryPolicy{})
	if !errors.Is(err, eval.ErrTrajectoryFailed) || r.Score != 0 || r.Passed {
		t.Fatal(r, err)
	}
}

func TestTrajectoryRejectsInvalidData(t *testing.T) {
	for name, change := range map[string]func([]trace.SpanData){
		"cycle":              func(s []trace.SpanData) { s[1].ParentID, s[2].ParentID = s[2].SpanID, s[1].SpanID },
		"orphan":             func(s []trace.SpanData) { s[2].ParentID = "missing" },
		"duplicate":          func(s []trace.SpanData) { s[2].SpanID = s[1].SpanID },
		"two roots":          func(s []trace.SpanData) { s[1].ParentID = "" },
		"two traces":         func(s []trace.SpanData) { s[2].TraceID = "other" },
		"running":            func(s []trace.SpanData) { s[1].Status = trace.StatusRunning },
		"invalid end":        func(s []trace.SpanData) { s[1].End = time.Time{} },
		"unsafe name":        func(s []trace.SpanData) { s[2].Kind, s[2].Name = trace.KindTool, "private input" },
		"inconsistent total": func(s []trace.SpanData) { s[1].Attrs["tokens_total"] = 1 },
		"bad tokens":         func(s []trace.SpanData) { s[2].Attrs["tokens_total"] = 0.5 },
		"null":               func(s []trace.SpanData) { s[2].Attrs["tokens_total"] = nil },
		"bad cost":           func(s []trace.SpanData) { s[1].Attrs[trace.AttrCostUSD] = math.NaN() },
		"negative":           func(s []trace.SpanData) { s[1].Attrs[trace.AttrCostUSD] = -0.5 },
	} {
		t.Run(name, func(t *testing.T) {
			s := trajectory()
			change(s)
			if r, err := eval.EvaluateTrajectory(s, eval.TrajectoryPolicy{}); err == nil || errors.Is(err, eval.ErrTrajectoryFailed) || r.Passed {
				t.Fatal("invalid trace produced a score", r, err)
			}
		})
	}
	if _, err := eval.EvaluateTrajectory(nil, eval.TrajectoryPolicy{}); err == nil {
		t.Fatal("accepted empty trace")
	}
	for _, policy := range []eval.TrajectoryPolicy{{MaxTokens: -1}, {MaxCostUSD: math.Inf(1)}, {ForbiddenTools: []string{""}}} {
		if _, err := eval.EvaluateTrajectory(trajectory(), policy); err == nil {
			t.Fatal("accepted invalid policy", policy)
		}
	}
}
