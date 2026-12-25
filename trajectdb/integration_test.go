package trajectdb_test

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/eval"
	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/trajectdb"
)

// This writes synthetic traces and scores to a disposable TrajectDB project.
// Opt in only on a test instance. All other tests run without a real backend.
func TestTrajectDBIntegration(t *testing.T) {
	if os.Getenv("FOREST_TEST_TRAJECTDB") != "1" {
		t.Skip("set FOREST_TEST_TRAJECTDB=1 with test project credentials")
	}
	writer, err := trajectdb.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	reader, err := trajectdb.ReaderFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := reader.Ready(ctx); err != nil {
		t.Fatal(err)
	}
	out, err := writer.Exporter()
	if err != nil {
		t.Fatal(err)
	}
	defer out.Shutdown(ctx)
	ctx = trace.WithRecorder(ctx, out)
	model := ai.NewFakeModel().RespondText("private answer", core.Usage{
		InputTokens: 12, OutputTokens: 5, TotalTokens: 17,
		CacheReadTokens: 4, CacheWriteTokens: 2, ReasoningTokens: 3,
	})
	reports, err := eval.CompareTraced(ctx, []eval.Case{{Input: "private question", Expected: "private answer"}}, []eval.Variant{{Name: "check", Model: model}}, eval.Exact, 1)
	if err != nil {
		t.Fatal(err)
	}
	result := reports[0].Results[0]
	if err := out.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if out.Exported() == 0 || out.Dropped() != 0 {
		t.Fatalf("unexpected export counts: %d / %d", out.Exported(), out.Dropped())
	}
	score := trajectdb.Score{TraceID: result.TraceID, SpanID: result.SpanID, Name: "exact", Version: "v1", Value: 0, Pass: false}
	if err := writer.WriteScore(ctx, score); err != nil {
		t.Fatal(err)
	}
	score.Value = result.Score
	score.Pass = true
	if err := writer.WriteScore(ctx, score); err != nil {
		t.Fatal(err)
	}
	scores, err := reader.Scores(ctx, result.TraceID)
	if err != nil || len(scores) != 1 || scores[0] != score || score.Value != 1 {
		t.Fatalf("scores: %+v %v", scores, err)
	}
	recent, err := reader.Recent(ctx, 10)
	if err != nil || len(recent) == 0 {
		t.Fatalf("recent: %v %v", recent, err)
	}
	got, err := reader.Trace(ctx, result.TraceID)
	if err != nil || len(got.Spans) == 0 || got.Truncated {
		t.Fatalf("trace: %v %v", got, err)
	}
	b, _ := json.Marshal(got)
	if strings.Contains(string(b), "private") {
		t.Error("exposed model payload")
	}
	var measured int
	for _, s := range got.Spans {
		if s.Kind == "LLM" {
			measured++
			if s.InputTokens != 12 || s.OutputTokens != 5 || s.CacheReadTokens != 4 || s.CacheWriteTokens != 2 || s.ReasoningTokens != 3 {
				t.Fatalf("model measurements changed in transit: %+v", s)
			}
		}
	}
	if measured != 1 {
		t.Fatal("expected one measured LLM call")
	}
	t.Setenv("TRAJECTDB_PROJECT_ID", "other_"+result.TraceID)
	other, err := trajectdb.ReaderFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Trace(ctx, result.TraceID); !errors.Is(err, trajectdb.ErrNotFound) {
		t.Fatalf("trace visible outside its project: %v", err)
	}
	if rows, err := other.Scores(ctx, result.TraceID); err != nil || len(rows) != 0 {
		t.Fatalf("score visible outside its project: %v", err)
	}
}
