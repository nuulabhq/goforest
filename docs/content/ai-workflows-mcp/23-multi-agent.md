# Multi-agent coordination

Route a visitor question to a specialist, pass a draft through a second agent, and decide when parallel review is worth the extra work.

## Route the question and polish the answer

A visitor asks where to collect a permit. Authorize the visitor once, then pass the supervisor two registries. One can read permit records and the other can read public routes. The editor only receives the selected specialist’s answer. Give it a narrow instruction and no access to the underlying tools.

```go
package example

import (
	"context"
	"fmt"

	"github.com/nuulabhq/goforest/agent"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

func VisitorAnswer(ctx context.Context, model core.LLM, permits, trails *tools.Registry, question string) (string, error) {
	router := agent.NewKeywordRouter().
		AddKeywords("permits", "permit", "reservation").
		AddKeywords("trails", "route", "distance")
	desk := agent.NewSupervisor(model, router).
		AddAgent("permits", agent.New(model, permits, agent.WithMaxIterations(4))).
		AddAgent("trails", agent.New(model, trails, agent.WithMaxIterations(4)))
	draft, err := desk.Run(ctx, question)
	if err != nil {
		return "", fmt.Errorf("specialist: %w", err)
	}
	editor := agent.New(model, nil, agent.WithMaxIterations(2),
		agent.WithSystemPrompt("Edit for clarity. Preserve locations and deadlines. "+agent.DefaultConfig().SystemPrompt))
	answer, err := editor.Run(ctx, draft.Output)
	if err != nil {
		return "", fmt.Errorf("editor: %w", err)
	}
	return answer.Output, nil
}
```

Call `VisitorAnswer(ctx, model, permits, trails, "Where do I collect my permit?")` under the request deadline. The keyword router selects `permits` and the supervisor records the handoff in `draft.Delegations`. If the specialist retrieves “Visitor center, by 5 pm,” check that the edited answer still contains both facts. The supervisor chooses one specialist. For a question that needs both, request both results explicitly.

## Compare proposals with a debate

For a draft detour notice, ask a field specialist and an accessibility reviewer to examine the same plan and respond to each other. Use distinct agents with role-specific prompts. Supply the proposed text and the original policy together in `topic`.

```go
review, err := agent.NewDebate(model).
    WithDebaters(field, accessibility).
    WithRounds(2).
    WithModerator(model).
    Run(ctx, topic)
if err != nil { return err }
for _, round := range review.Rounds {
    if len(round.Statements) != 2 {
        return errors.New("incomplete detour review")
    }
}
if review.Conclusion == "" { return errors.New("missing moderator summary") }
```

A [Debate](/reference/agent#Debate) visits participants in order. The first round asks for initial positions. Later prompts include statements from other participants. Two rounds with two participants mean four agent runs plus the moderator’s summary. A failed participant can be skipped, and a failed moderation request can leave an empty conclusion. Enforce your completeness policy before publishing a summary.

## Combine independent answers or take a vote

Use an [ensemble](/reference/agent#Ensemble) when the application can combine several useful answers directly. These reviewers run in parallel. Sort the successful outputs if you need a reproducible display order.

```go
notes, err := agent.NewEnsemble().Add(field).Add(accessibility).
    WithCombiner(func(parts []string) string {
        sort.Strings(parts)
        return strings.Join(parts, "\n\n")
    }).Run(ctx, topic)
```

An ensemble discards failed answers and returns an error if all agents fail. Use [consensus](/reference/agent#Consensus) for a constrained choice. Ask each voter to return one of the same exact labels. A period or a sentence of explanation can split a vote.

```go
vote, err := agent.NewConsensus(model).
    WithVoters(first, second, third).
    WithStrategy(agent.MajorityVote).
    Decide(ctx, "Classify as routine or escalate. Return only the label.\n"+ticket)
if err != nil { return err }
if vote.Decision != "routine" { return escalate(ticket) }
```

A majority needs more than half the votes. `Agreement` is a fraction. Three independent runs can still agree on an incorrect fact. Check the authoritative record for decisions such as trail closures.

## Delegate a variable number of subtasks

Use a [hierarchical supervisor](/reference/agent#HierarchicalSupervisor) when you cannot list every subtask ahead of time. The root and its children receive a `spawn_agent` tool and copies of the available tool registrations. Restrict this registry to capabilities every descendant may use.

```go
research := agent.NewHierarchicalSupervisor(model, publicLookups).
    WithDepth(2).WithSpawnLimit(4)
report, err := research.Run(ctx, "Compare the open routes in each district")
if err != nil { return err }
slog.Info("route review", "agents", report.TotalAgents)
```

Depth begins at zero. The active agent limit counts the root and active parents as well as children. A completed child frees a slot, so the lifetime count can exceed the active limit. Give each independent run its own supervisor, set a deadline and inspect `AgentTree` when delegation grows.

## Choose the relationship between tasks

A park office receives a request about a permit. A permit specialist can answer it. A separate editor may condense that answer for a small display. If two independent rangers must check the wording, both should see the same draft. These are three different relationships between tasks.

| Requirement | Forest API | What you receive |
| --- | --- | --- |
| Pick one specialist | [NewSupervisor](/reference/agent#NewSupervisor) | A selected agent, delegation record and final output |
| Refine a draft in a known order | [NewPipeline](/reference/agent#NewPipeline) | The final stage's run result |
| Collect independent reviews | [NewTeam](/reference/agent#NewTeam) | A map of results by agent name |
| Combine multiple votes | [NewConsensus](/reference/agent#NewConsensus) | A decision with the underlying votes |
| Route again using application data | [network.New](/reference/agent/network#New) | The last output, shared typed state and history |

A deterministic rule is enough to send a permit request to the permit desk. Start there. A second model call to select the destination adds latency and another possible failure.

## Test routing and sequential handoff

Save `coordination_test.go` and run `go test -v coordination_test.go` from your application module. All three responses are scripted. If the supervisor chooses the wrong specialist, the test catches it even when both agents return plausible text.

```go
package example_test

import (
	"testing"

	"github.com/nuulabhq/goforest/agent"
	"github.com/nuulabhq/goforest/ai"
)

func TestPermitRouting(t *testing.T) {
	answer := func(text string) *ai.FakeModel {
		return ai.NewFakeModel().RespondJSON(map[string]string{
			"action": "final_answer", "action_input": text,
		})
	}
	permits := answer("Pick up your permit at the visitor center before 5 pm.")
	trails := answer("The Cedar trail is open.")
	router := agent.NewKeywordRouter().
		AddKeywords("permits", "permit", "reservation").
		AddKeywords("trails", "distance", "route")

	desk := agent.NewSupervisor(ai.NewFakeModel(), router).
		AddAgent("permits", agent.New(permits, nil)).
		AddAgent("trails", agent.New(trails, nil))
	handoff, err := desk.Run(t.Context(), "Where do I collect my permit?")
	if err != nil {
		t.Fatal(err)
	}
	if len(handoff.Delegations) != 1 || handoff.Delegations[0].Agent != "permits" ||
		permits.CallCount() != 1 || trails.CallCount() != 0 {
		t.Fatal("wrong specialist")
	}

	editor := answer("Collect at the visitor center by 5 pm.")
	stage := agent.New(editor, nil, agent.WithID("editor"))
	final, err := agent.NewPipeline().Add(stage).Run(t.Context(), handoff.Output)
	if err != nil {
		t.Fatal(err)
	}
	calls := editor.Calls()
	if len(calls) != 1 || len(calls[0].Messages) == 0 {
		t.Fatal("expected one editor request")
	}
	messages := calls[0].Messages
	if messages[len(messages)-1].Content != handoff.Output {
		t.Fatal("editor did not receive the specialist's answer")
	}
	t.Log(final.Output)
}
```

Expect the answer “Collect at the visitor center by 5 pm.” The assertions establish two facts that the final text alone could hide. Only the permit specialist ran. The editor saw the exact specialist response. In a production prompt, describe the editor's task and require it to preserve deadlines and locations. The fake response demonstrates the handoff. Evaluate real edits separately against examples that include deadlines and locations.

## Make the routing decision predictable

`KeywordRouter` counts matching keyword substrings and compares the scores of available agents. It matches ASCII letters case-insensitively. A task containing both “reservation” and “permit” scores twice for the permit specialist. An input with neither a permit nor a trail keyword falls back to the first available name.

The supervisor obtains available names from a Go map. Ties and no-match cases therefore need an explicit rule if the destination matters. Implement [Router](/reference/agent#Router) when an ambiguous question should go to a general desk. Return a registered name or an error. Add a test with “Where do I go?” and another with “Do I need a permit for this route?” to cover both cases.

An LLM router can classify natural-language tasks against a longer roster. Keep its responsibility narrow. The selected agent should have its own registry of permitted actions. Routing and authorization answer different questions.

## Preserve information across a pipeline

Every successful stage receives the preceding stage's `Output` as its entire new task. If the editor needs the original question, source record ID and response, have the specialist return an object containing all three or coordinate those fields in Go. A pipeline returns the last run result and resets each successful agent after its stage. Capture intermediate outputs using hooks when you need a full audit trail.

A failing stage returns its partial result and wraps the error with its zero-based stage index. The following stages do not run. Retrying the whole pipeline may repeat work already completed. Isolate any externally visible write in a final, [reviewable operation](/docs/ai-workflows-mcp/approvals).

## Review a draft in parallel

`NewTeam(model).AddAgent("editor", a).AddAgent("reviewer", b)` creates a named team. `RunAll(ctx, draft)` starts each member with the same input and waits for all of them. Use distinct agent instances. Registering one agent twice would still serialize work on that instance and share its memory.

Read the results by name and inspect each `RunResult.Error`. `RunSelected` skips unregistered names, so verify every mandatory reviewer contributed before acting. If you need a single choice, define the allowed answers first and use a consensus strategy that matches your rules. Free-form versions of “approved” are difficult to count reliably.

For a review that can send the draft back to the editor, follow [typed agent networks](/docs/ai-workflows-mcp/agent-networks). Run the [routing and trace tests](https://github.com/nuulabhq/goforest/blob/v0.6.1/agent/trace_test.go) from the Forest checkout.

```bash
go test -count=1 -v ./agent -run '^Test(Trace_ToolErrorAndRouting|HierarchicalSupervisor_SpawnsSubAgent)$'
```
