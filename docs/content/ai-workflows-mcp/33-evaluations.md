# Model evaluations

Compare two versions of an assistant on the same examples, inspect a failed score and turn the comparison into a repeatable release check.

This chapter scores the **answer**. To catch an agent reaching a correct answer through a forbidden tool, [grade its recorded calls](/docs/ai-workflows-mcp/trajectory-checks). Use [CompareTraced with TrajectDB](/docs/ai-workflows-mcp/trajectdb) when you need a link from each score back to the run.

## Compare two routing prompts before release

A support application sends permit requests to one team and trail questions to another. Keep a labeled set of de-identified questions under version control. Pass the same deployed model into two named variants so the initial experiment changes only the instructions.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/eval"
)

func CompareRouters(ctx context.Context, model core.LLM, cases []eval.Case, pricePerThousand float64) ([]eval.Report, error) {
	variants := []eval.Variant{
		{Name: "current", Model: model, USDPerK: pricePerThousand,
			System: "Return only permits or trails."},
		{Name: "candidate", Model: model, USDPerK: pricePerThousand,
			System: "Reservations and changes belong to permits. Route conditions belong to trails. Return only permits or trails."},
	}
	return eval.Compare(ctx, cases, variants, eval.Exact, 0.95)
}
```

The threshold is a product decision. At 0.95, a 20-case sample with one wrong answer reaches the target exactly. With only three cases, all three must pass. Record the deployed model ID, prompt version, examples and scoring rule with each report so a later run can reproduce the same experiment.

```go
reports, gateErr := CompareRouters(ctx, model, examples, cfg.PricePerThousand)
for _, report := range reports {
    slog.Info("routing score", "variant", report.Variant,
        "mean", report.Mean, "duration", report.Duration, "cost", report.CostUSD)
    for _, item := range report.Results {
        if item.Score < 1 {
            saveForReview(report.Variant, item.Case, item.Answer)
        }
    }
}
return gateErr
```

Compare returns reports even when a variant misses the gate. A failing baseline can make the overall command fail while the candidate meets its target. To block deployment solely on the candidate, run a separate candidate-only comparison with the release threshold. Inspect high-impact categories independently of the overall mean.

## Pick a scoring rule you can explain

For free-form summaries, a literal match is brittle. Define a rubric and use [Judge](/reference/eval#Judge) with a separately configured model. Review several comparisons by hand before relying on that judge.

```go
grader := eval.Judge(reviewer, "Reward accurate pickup location and time. Penalize invented details.")
reports, err := eval.Compare(ctx, summaries, variants, grader, 0.9)
```

Budget the reviewer’s model calls separately. A classifier with only two exact labels should generally keep the deterministic grader. Use the [offline testing tools](/docs/ai-workflows-mcp/testing) when verifying that a scoring change itself behaves as intended.

## Define a measurable task first

A visitor help desk routes messages to one of two queues, `permits` or `trails`. The downstream service expects an exact label. A reply such as “That sounds like a permit question” is helpful to a reader but unusable as a routing key. For this task, exact comparison is appropriate.

An [eval.Case](/reference/eval#Case) contains input and the expected answer. A [Variant](/reference/eval#Variant) identifies a model, an optional system instruction and an optional flat cost estimate. [Compare](/reference/eval#Compare) evaluates every case for each variant and returns a report per completed variant. The caller chooses a grader and a minimum acceptable mean.

Keep cases small enough to inspect by hand. Start with a normal request, then add ambiguous wording, a closely related topic and a case that previously failed. A passing average alone cannot tell you which visitors received the wrong advice.

## Reproduce a failed comparison offline

Save `evaluation_test.go` and run `go test -v evaluation_test.go`. The test intentionally includes a failing variant and checks that Forest reports it. The Go test itself should pass.

```go
package example_test

import (
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/eval"
)

func TestDeskClassification(t *testing.T) {
	cases := []eval.Case{
		{Input: "Where can I reserve a campsite?", Expected: "permits"},
		{Input: "How steep is the Cedar path?", Expected: "trails"},
		{Input: "Can I change a reservation?", Expected: "permits"},
	}
	replies := func(labels ...string) *ai.FakeModel {
		model := ai.NewFakeModel()
		for _, label := range labels {
			model.RespondText(label, core.Usage{
				InputTokens: 8, OutputTokens: 2, TotalTokens: 10,
			})
		}
		return model
	}
	variants := []eval.Variant{
		{Name: "baseline", Model: replies("permits", "trails", "trails"), USDPerK: 0.02},
		{Name: "candidate", Model: replies("permits", "trails", " permits "), USDPerK: 0.02},
	}
	reports, err := eval.Compare(t.Context(), cases, variants, eval.Exact, 0.9)
	if err == nil || !strings.Contains(err.Error(), "baseline") {
		t.Fatalf("expected a baseline failure, got %v", err)
	}
	if len(reports) != 2 || reports[0].Results[2].Score != 0 || reports[1].Mean != 1 {
		t.Fatalf("unexpected reports %+v", reports)
	}
	for _, report := range reports {
		t.Logf("%s mean %.3f estimated cost %.4f", report.Variant,
			report.Mean, report.CostUSD)
	}
}
```

The baseline scores `0.667`. The candidate scores `1.000` because [Exact](/reference/eval#Exact) trims leading and trailing whitespace before comparing text. It still considers `Permits` and `permits` different. The numerical cost in this test uses an invented rate to demonstrate the arithmetic.

Each variant consumes 30 scripted tokens. At 0.02 per thousand tokens, the reported estimate is `0.0006`. This rate is a single multiplier on total tokens. For separate input, output and cached-token rates, use the application's pricing data and the per-case usage fields. See the [pricing playground](/playground?tab=ai).

## Read the reports even when the gate fails

Forest computes a mean for each variant. A mean below the threshold creates a failure, and the comparison continues to the other variants. The final error joins these threshold failures. Equality passes. A generation or grading error can end evaluation earlier, leaving reports only for previously completed variants.

| Observation | Likely cause | What to inspect |
| --- | --- | --- |
| `invalid evaluation settings` | Missing cases, variants or grader, or an invalid threshold | Validate the input dataset and a threshold between zero and one. |
| `score outside [0,1]` | A custom grader returned an out-of-range value or NaN | Normalize the score and handle empty answers. |
| A variant's mean fell below the threshold | One or more cases earned insufficient credit | Compare `Result.Answer`, `Result.Case.Expected` and `Result.Score`. |
| All answers match but the cost is zero | Missing reported token totals or a zero rate | Check the model's usage fields and the configured rate. |

A working CI gate should fail the build when the candidate violates its threshold. The example instead asserts a known regression so you can verify the gate itself. In your release test, record each failing case, then pass the comparison error to `t.Fatal`.

## Pick a grader that matches the contract

For a structured result, implement [Grader](/reference/eval#Grader) with a function that decodes the response and scores the required fields. Decide explicitly whether malformed output is a scored failure or a grader error. A score of zero lets you collect the rest of the cases. Returning an error interrupts that evaluation.

For open-ended wording, [Judge](/reference/eval#Judge) passes the case and candidate answer to a model with a rubric and parses a numeric response. This introduces another model call and another source of variation. Keep a small, human-checked calibration set and treat judge latency and cost separately. Use deterministic checks for labels, required IDs and exact policy limits where possible.

## Build a useful regression suite

Use distinct fake models for each variant so their response queues remain independent. Scripted tests protect the comparison logic. A separate evaluation against your intended model and representative data is needed to measure actual answer quality. Keep the system prompt, model selection and dataset revision alongside the results.

For a retrieval assistant, score source selection independently of answer wording. A fluent answer based on an obsolete handbook should fail the [retrieval check](/docs/ai-workflows-mcp/retrieval).

Run the [framework evaluation test](https://github.com/nuulabhq/goforest/blob/v0.6.0/eval/eval_test.go) from the checkout, then inspect a realistic request in the [support agent application](/examples/16_ai_support_agent).

```bash
go test -count=1 -v ./eval -run '^TestGatesAndPolicy$'
```
