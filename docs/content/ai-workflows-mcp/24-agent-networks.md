# Agent networks with typed state

Let a reviewer send a draft back for one correction and stop only when your program can verify the decision.

## Build an editorial workflow with an explicit terminal state

When every notice needs a draft and a review, use an [agent state machine](/reference/agent#StateMachine). Define the next state in Go. Keep the original trail record available to the reviewer through a read-only tool or a trusted system instruction. Each transition forwards the previous state’s output as the next task.

```go
package example

import (
	"context"
	"errors"

	"github.com/nuulabhq/goforest/agent"
	"github.com/nuulabhq/goforest/core"
)

func CheckNotice(ctx context.Context, model core.LLM, record string) (string, error) {
	makeAgent := func(role string) *agent.Agent {
		prompt := role + "\nSource record: " + record + "\n" + agent.DefaultConfig().SystemPrompt
		return agent.New(model, nil, agent.WithSystemPrompt(prompt), agent.WithMaxIterations(2))
	}
	sm := agent.NewStateMachine(model, nil)
	sm.State("draft").WithAgent(makeAgent("Write a concise public notice.")).
		OnComplete("review").Build()
	sm.State("review").WithAgent(makeAgent("Compare the draft with the source. Return accept or revise.")).Build()
	result, err := sm.SetInitialState("draft").Run(ctx, "Draft the closure notice")
	if err != nil {
		return "", err
	}
	for _, name := range []string{"draft", "review"} {
		step := result.StateResults[name]
		if step == nil {
			return "", errors.New("incomplete notice review")
		}
		if step.Error != nil {
			return "", step.Error
		}
	}
	if result.FinalState != "review" || result.StateResults["review"].Output != "accept" {
		return "", errors.New("notice needs revision")
	}
	return result.StateResults["draft"].Output, nil
}
```

A successful call returns the draft, leaving the reviewer’s verdict in its own state result. No transition on the `review` state ends the run. A missing error transition can also end the run with a failed state, so check the individual state results even when `Run` returns a nil error. This example treats every verdict except the exact word `accept` as a request for revision.

## Guard entry and handle failures

Build transitions before calling `Run`. The machine uses `complete` after a successful agent call and `error` after a failed one. A reviewer saying “revise” is still a successful call. Use a code router for decisions based on output content.

```go
sm.SetContext("revision", revision)
sm.State("draft").WithAgent(writer).
    OnEnter(func(ctx context.Context, data map[string]any) error {
        return checkRevision(ctx, data["revision"])
    }).
    OnComplete("review").
    OnEvent("error", "escalate").Build()
sm.State("escalate").WithAgent(escalationWriter).Build()
```

An entry or exit callback error aborts the run directly. `OnExit` also runs after a failed agent call. Keep durable writes out of that callback until you have verified the decision. A state’s most recent result replaces its earlier result in `StateResults`. Use `StatesVisited` to inspect the order and a separate record for each draft if you need an audit trail.

## Route according to structured application state

For a bounded revision loop, store the pending draft separately from the model’s verdict. Pass a new network the request’s writer and reviewer. This minimal code router uses the number of completed calls to alternate roles.

```go
type Review struct { Draft string; Accepted bool }
route := network.NewCodeRouter(func(turn *network.RoutingContext[Review]) *agent.Agent {
    if turn.CallCount == 0 { return writer }
    if turn.CallCount%2 == 1 {
        turn.State.Update(func(s *Review) { s.Draft = turn.Input })
        return reviewer
    }
    if turn.Input == "accept" {
        turn.State.Update(func(s *Review) { s.Accepted = true })
        return nil
    }
    if turn.CallCount >= 4 { return nil }
    return writer
})
desk := network.New(network.Config[Review]{
    Name: "notices", Agents: []*agent.Agent{writer, reviewer},
    Router: route, MaxIter: 5,
})
result, err := desk.Run(ctx, task)
```

Only publish `result.State.Get().Draft` when the call succeeds and `Accepted` is true. A nil router choice can also mean the revision allowance ran out. For a network with optional participants, route by the previous participant’s identity as in the runnable example below.

## Model a review as state

A pipeline fits an edit that always moves forward. A review sometimes needs another pass. To model that choice, keep a small piece of application data alongside the model's text. Track how many drafts exist, whether the reviewer accepted the last one and which draft visitors should see.

A [network.Config](/reference/agent/network#Config) connects a set of agents, a router and an initial value of your own Go type. The router receives [RoutingContext](/reference/agent/network#RoutingContext) before each turn. It can return an agent to run, or `nil` to finish.

The previous agent's output becomes the next agent's input. That is useful for feedback. The reviewer’s “accept” can become the final output. Store the draft independently so it is still available for publication.

## Run a two-pass review

Save this as `network_test.go` and run `go test -v network_test.go` in your module. The fake writer and reviewer have different response queues. A missing correction or an extra review will break the assertions.

```go
package example_test

import (
	"testing"

	"github.com/nuulabhq/goforest/agent"
	"github.com/nuulabhq/goforest/agent/network"
	"github.com/nuulabhq/goforest/ai"
)

func TestDraftReview(t *testing.T) {
	type review struct {
		Draft    string
		Attempts int
		Accepted bool
	}
	specialist := func(name string, replies ...string) *agent.Agent {
		model := ai.NewFakeModel()
		for _, reply := range replies {
			model.RespondJSON(map[string]string{
				"action": "final_answer", "action_input": reply,
			})
		}
		prompt := "You are a " + name + ". " + agent.DefaultConfig().SystemPrompt
		return agent.New(model, nil, agent.WithSystemPrompt(prompt))
	}
	writer := specialist("writer", "Trail closes soon.", "Cedar closes at 5 pm.")
	reviewer := specialist("reviewer", "Include the trail and time.", "accept")
	route := network.NewCodeRouter(func(turn *network.RoutingContext[review]) *agent.Agent {
		if turn.CallCount == 0 {
			return writer
		}
		if turn.LastResult.AgentName == "writer" {
			turn.State.Update(func(s *review) {
				s.Attempts++
				s.Draft = turn.Input
			})
			return reviewer
		}
		if turn.Input == "accept" {
			turn.State.Update(func(s *review) { s.Accepted = true })
			return nil
		}
		if turn.State.Get().Attempts >= 2 {
			return nil
		}
		return writer
	})
	desk := network.New(network.Config[review]{
		Name: "trail-notices", Agents: []*agent.Agent{writer, reviewer},
		Router: route, MaxIter: 5,
	})
	result, err := desk.Run(t.Context(), "Draft a notice for Cedar closing at 5 pm.")
	if err != nil {
		t.Fatal(err)
	}
	decision := result.State.Get()
	if !decision.Accepted || decision.Attempts != 2 || len(result.History) != 4 ||
		decision.Draft != "Cedar closes at 5 pm." {
		t.Fatalf("unresolved review %+v", decision)
	}
	t.Log(decision.Draft)
}
```

The expected sequence is writer, reviewer, writer, reviewer. The fifth routing decision sees `accept` and returns `nil`. The test prints “Cedar closes at 5 pm.” A real application should validate a structured review response before changing the accepted flag. Keep publication behind an authorized operation.

## Separate completion from the iteration limit

The network's `MaxIter` counts routing iterations. Each selected agent also has an individual model iteration limit. With `MaxIter: 4` in the example, all four agents' turns run, but the router never evaluates the last answer. The network can return a successful Go result containing unfinished state. Try this change and observe which test condition fails.

A zero `MaxIter` selects the default of ten. A router that returns `nil` on the first turn returns an empty output with no error. A missing router is a configuration error. Define a completion condition that can distinguish deliberate early exit, rejected work and exhausted iterations.

## Choose a router

- [NewSequentialRouter](/reference/agent/network#NewSequentialRouter) selects by accumulated call count. Use it for a fixed execution order with shared state.
- [NewCodeRouter](/reference/agent/network#NewCodeRouter) receives typed state and can express business conditions directly. It makes branch coverage straightforward.
- [NewHybridRouter](/reference/agent/network#NewHybridRouter) tries your function first. If that function returns nil, an optional predicate can prevent model routing. The model is otherwise asked for an agent name or `DONE`. An unrecognized name produces no selection. Check completion explicitly.

The network indexes agents by `Agent.Name()`. In this implementation a prompt beginning with `You are a writer.` makes the name `writer`. `WithID` sets a tracing identifier. Two agents with the same derived name compete for one entry in the routing map. Assert `desk.Agent("writer") == writer` during setup if your router looks up names.

## Isolate requests and observe transitions

The network stores its state on the network instance. Reusing it also reuses its history and call count. Build a fresh network and fresh agents per independent task unless you intentionally carry that state forward. Use [State.Update](/reference/agent/state#State.Update) for a read-modify-write operation on the typed value. Treat maps and slices inside the value as shared references when copying data out.

Use `NetworkHooks.OnRoute` for selection counts and `OnAgentEnd` to measure successful turns. Avoid logging raw drafts, tool arguments or the whole history by default. A cancellation between turns stops the network and returns a context error.

Run the [network tests](https://github.com/nuulabhq/goforest/blob/v0.6.0/agent/network/network_test.go) from the repository root.

```bash
go test -count=1 -v ./agent/network ./agent/state
```

Compare this loop with a [fixed pipeline](/docs/ai-workflows-mcp/multi-agent), or add a [human decision](/docs/ai-workflows-mcp/approvals) before publication.
