package eval_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/eval"
	"github.com/nuulabhq/goforest/trace"
)

func TestCompareTracedCorrelatesCases(t *testing.T) {
	store := trace.NewMemoryStore(4)
	ctx := trace.WithRecorder(t.Context(), store)
	cases := []eval.Case{
		{Input: "private-query-1", Expected: "private-reply-1"},
		{Input: "private-query-2", Expected: "private-reply-2"},
	}
	usage := core.Usage{TotalTokens: 25}
	models := []eval.Variant{
		{Name: "v1", USDPerK: 1, Model: ai.NewFakeModel().RespondText("private-reply-1", usage).RespondText("private-wrong", usage)},
		{Name: "v2", USDPerK: 1, Model: ai.NewFakeModel().RespondText("private-reply-1", usage).RespondText("private-reply-2", usage)},
	}
	reports, err := eval.CompareTraced(ctx, cases, models, eval.Exact, 0.75)
	if err == nil || !strings.Contains(err.Error(), "v1") || len(reports) != 2 || reports[0].Mean != 0.5 || reports[1].Mean != 1 {
		t.Fatalf("expected both variants and one failing threshold: %+v %v", reports, err)
	}
	seen := map[string]bool{}
	for i, report := range reports {
		if report.Variant != models[i].Name || len(report.Results) != 2 || report.CostUSD != 0.05 {
			t.Fatal(report)
		}
		for j, result := range report.Results {
			if seen[result.TraceID] || result.TraceID == "" || result.SpanID == "" || result.Case != cases[j] {
				t.Fatalf("bad case correlation for variant %d, case %d", i, j)
			}
			seen[result.TraceID] = true
			span, ok := store.Span(result.TraceID, result.SpanID)
			if !ok || span.Name != "eval.case" || span.ParentID != "" || span.Status != trace.StatusOK ||
				span.Attrs["eval.score"] != result.Score || span.Attrs["eval.case_index"] != j ||
				span.Attrs["eval.min_score"] != 0.75 || span.Attrs["eval.variant"] != report.Variant ||
				span.Attrs["eval.tokens"] != 25 || span.Attrs["eval.cost_usd"] != 0.025 {
				t.Fatal(span)
			}
			data, err := json.Marshal(span)
			if err != nil || strings.Contains(string(data), "private-") {
				t.Fatal("sensitive content in eval.case", err)
			}
			tree, _ := store.Trace(result.TraceID)
			r, err := eval.EvaluateTrajectory(tree, eval.TrajectoryPolicy{MaxTokens: 25})
			if err != nil || !r.Passed || r.Tokens != 25 || r.ModelCalls != 1 || r.RootSpanID != result.SpanID {
				t.Fatal(r, err)
			}
		}
	}
}

func TestTraceContextAndLegacyComparison(t *testing.T) {
	cases := []eval.Case{{Input: "query", Expected: "ok"}}
	model := ai.NewFakeModel().RespondText("ok").RespondText("ok")
	variants := []eval.Variant{{Name: "router", Model: model}}
	if _, err := eval.CompareTraced(t.Context(), cases, variants, eval.Exact, 0); err == nil || model.CallCount() != 0 {
		t.Fatal("should require a recorder before running the model")
	}
	store := trace.NewMemoryStore(2)
	ctx, parent := trace.Start(trace.WithRecorder(t.Context(), store), trace.KindWorkflow, "review")
	grade := func(ctx context.Context, c eval.Case, got string) (float64, error) {
		if s := trace.FromContext(ctx); s == nil || s.Name != "eval.case" || s.ParentID != parent.SpanID {
			t.Fatal("grader did not inherit case context")
		}
		return eval.Exact(ctx, c, got)
	}
	legacy, err := eval.Compare(ctx, cases, variants, grade, 1)
	if err != nil || legacy[0].Mean != 1 || legacy[0].Results[0].Answer != "ok" {
		t.Fatal(legacy, err)
	}
	traced, err := eval.CompareTraced(ctx, cases, variants, grade, 1)
	parent.End(err)
	if err != nil || traced[0].Results[0].TraceID != parent.TraceID {
		t.Fatal(traced, err)
	}
	spans, _ := store.Trace(parent.TraceID)
	count := 0
	for _, span := range spans {
		if span.Name == "eval.case" {
			count++
		}
	}
	if count != 2 {
		t.Fatal("expected both APIs to record a case")
	}
}

func TestFailedCasesCloseWithoutSensitiveMetadata(t *testing.T) {
	for _, test := range []struct {
		name   string
		model  *ai.FakeModel
		grade  eval.Grader
		status trace.Status
	}{
		{"model", ai.NewFakeModel().RespondError(errors.New("private-model")), eval.Exact, trace.StatusError},
		{"cancel", ai.NewFakeModel().RespondError(context.Canceled), eval.Exact, trace.StatusCancelled},
		{"grader", ai.NewFakeModel().RespondText("ok"), func(context.Context, eval.Case, string) (float64, error) {
			return 0, errors.New("private-grader")
		}, trace.StatusError},
		{"score", ai.NewFakeModel().RespondText("ok"), func(context.Context, eval.Case, string) (float64, error) {
			return math.NaN(), nil
		}, trace.StatusError},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := trace.NewMemoryStore(1)
			ctx := trace.WithRecorder(t.Context(), store)
			_, err := eval.CompareTraced(ctx, []eval.Case{{Input: "private-input", Expected: "ok"}},
				[]eval.Variant{{Name: "test", Model: test.model}}, test.grade, 0)
			if err == nil {
				t.Fatal("missing comparison error")
			}
			runs := store.Search(trace.Query{})
			if len(runs) != 1 || runs[0].Root.Status != test.status || runs[0].Running != 0 {
				t.Fatal(runs)
			}
			data, err := json.Marshal(runs[0].Root)
			if err != nil || strings.Contains(string(data), "private-") {
				t.Fatal("private text in case metadata")
			}
		})
	}
}
