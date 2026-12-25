# Human approval for tool calls

Pause a proposed trail closure, inspect its arguments, and resume the same conversation after a reviewer decides.

## Return a pending action to a reviewer

Build the [tool registry](/docs/ai-workflows-mcp/tools) with a `publish_notice` function that checks the trail, current revision and writer’s permissions. Mark that tool for approval when you configure the loop. Store the ledger in a persistent directory so the approval endpoint can find the proposal independently of the original request.

```go
package example

import (
	"context"
	"time"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

type NoticeService struct {
	Ledger *ai.ApprovalLedger
	Loop   *ai.ToolLoopAgent
}

func NewNoticeService(dir string, model core.LLM, registry *tools.Registry) (*NoticeService, error) {
	store, err := ai.NewFileApprovalStore(dir)
	if err != nil {
		return nil, err
	}
	loop := ai.NewToolLoopAgent(ai.ToolLoopConfig{Model: model, Tools: registry}).
		RequireApproval("publish_notice")
	return &NoticeService{Ledger: ai.NewApprovalLedger(store), Loop: loop}, nil
}

func (s *NoticeService) Propose(ctx context.Context, editor, prompt string) (*ai.ToolLoopResult, *ai.ApprovalRecord, error) {
	return s.Ledger.RunOrPropose(ctx, s.Loop, prompt, ai.ApprovalMeta{
		AgentName: "notices", RequestedBy: editor, TTL: time.Hour,
	})
}

func (s *NoticeService) Review(ctx context.Context, id, reviewer string, approve bool, reason string) (*ai.ApprovalRecord, error) {
	return s.Ledger.Decide(ctx, id, s.Loop, approve, reviewer, reason)
}
```

Use a model with structured tool calling. In your request handler, derive `editorID` from the authenticated session. Distinguish a completed answer from a proposal. Only the latter needs a review screen.

```go
run, pending, err := notices.Propose(ctx, editorID, "Post the verified Cedar closure")
if err != nil { return err }
if pending != nil {
    return c.JSON(202, map[string]string{"action_id": pending.ID})
}
return c.OK(run.Text)
```

The initial response can return `202 Accepted` while the trail is unchanged. In an authorized review handler, load the stored request through `Ledger.Get(ctx, id)`, verify the reviewer can decide on that park and display the original arguments. Accept the decision separately from the payload.

```go
record, err := notices.Review(ctx, actionID, reviewerID, true, "Verified revision 12")
if errors.Is(err, ai.ErrApprovalResolved) {
    return forest.Conflict("This decision was already recorded")
}
if err != nil { return err }
return c.OK(record.Status)
```

Reconstruct the service with the same directory, compatible tools and model configuration after a restart. For multiple replicas, choose a store that coordinates competing decisions and enforce idempotency inside the publication operation. A receipt cannot undo a message sent immediately before a process failure.

## Choose which operations need review

An assistant can look up the latest ranger report and draft a closure notice without supervision. Publishing the notice changes what visitors see. Register the lookup and publication as separate tools. Attach `RequireApproval("publish_notice")` to the [ToolLoopAgent](/reference/ai#ToolLoopAgent) that can publish.

When a model requests a gated call, the agent returns a result with `StoppedBy == "approval"`. Its `PendingApprovals` describe the tool names, arguments and call IDs that need a decision. An [ApprovalLedger](/reference/ai#ApprovalLedger) saves that result as a proposal. A reviewer can return later with the action ID. Your application must decide who can view the proposal and who can act on it.

```mermaid
flowchart TD
    T[Propose publication] --> P[Save pending action]
    P --> V{Still valid?}
    V -->|No| X[Expired]
    V -->|Yes| A{Approve?}
    A -->|No| R[Rejected]
    A -->|Yes| W[Publish notice]
    W --> S[Save outcome]
```

## Prove the write waits for approval

Save `approval_test.go` and run `go test -v approval_test.go` from a module using Forest. The handler only updates a local counter. A temporary directory stands in for the storage available across a process restart.

```go
package example_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/tools"
)

func TestReviewNotice(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	open := func() *ai.ApprovalLedger {
		store, err := ai.NewFileApprovalStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		return ai.NewApprovalLedger(store)
	}
	type notice struct {
		Trail string `json:"trail"`
	}
	writes := 0
	registry := tools.NewRegistry()
	publish := tools.NewTool("publish_notice", "Publish a verified closure",
		func(_ context.Context, in notice) (string, error) {
			if in.Trail != "cedar" {
				return "", errors.New("unexpected trail")
			}
			writes++
			return "posted", nil
		})
	if err := registry.Register(publish); err != nil {
		t.Fatal(err)
	}

	loop := func(model *ai.FakeModel) *ai.ToolLoopAgent {
		return ai.NewToolLoopAgent(ai.ToolLoopConfig{
			Model: model, Tools: registry,
		}).RequireApproval("publish_notice")
	}
	model := ai.NewFakeModel().RespondToolCall("call-1", "publish_notice", notice{"cedar"})
	paused, proposal, err := open().RunOrPropose(ctx, loop(model), "Post the Cedar closure",
		ai.ApprovalMeta{AgentName: "notices", RequestedBy: "editor", TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if proposal == nil || paused.StoppedBy != "approval" || writes != 0 {
		t.Fatal("expected a pending proposal with no writes")
	}

	ledger := open()
	pending, err := ledger.Pending(ctx)
	if err != nil || len(pending) != 1 || pending[0].ID != proposal.ID {
		t.Fatalf("could not reload proposal, error %v", err)
	}
	reviewerLoop := loop(ai.NewFakeModel().RespondText("Cedar notice posted."))
	done, err := ledger.Decide(ctx, proposal.ID, reviewerLoop, true, "ranger", "report confirmed")
	if err != nil {
		t.Fatal(err)
	}
	if done.Status != ai.ApprovalExecuted || writes != 1 {
		t.Fatalf("status %s, writes %d", done.Status, writes)
	}
	_, err = ledger.Decide(ctx, proposal.ID, reviewerLoop, true, "ranger")
	if !errors.Is(err, ai.ErrApprovalResolved) || writes != 1 {
		t.Fatalf("duplicate review returned %v, writes %d", err, writes)
	}
}
```

Expect `PASS: TestReviewNotice`. There are two separate model scripts. The first proposes a call. The second receives the tool result and writes the reply. Reopening the ledger demonstrates that progress lives in the saved snapshot. Restarting the conversation with the original prompt could generate an entirely different proposal.

## Present the right identifier to a reviewer

The proposal's `ID` selects a saved conversation. Each `ToolCall.ID` selects one call within that conversation. A model can request the same tool twice with different arguments. Display the requested operation, target trail and validated arguments separately for each call. Derive the reviewer's identity from the authenticated request.

| Method | Decision scope | Expected use |
| --- | --- | --- |
| `RunOrPropose` | Starts the run and saves a proposal if needed. | A normal answer may arrive with a nil proposal. |
| `Pending` | Lists records currently stored as pending. | Filter for the viewer's permitted records before display. |
| `Decide` | Applies one boolean to every pending call. | The reviewer accepts or rejects the entire set. |
| `DecideMany` | Accepts decisions keyed by tool call ID. | The reviewer can accept a different subset for each trail. |

For individual review, build the decisions map from the saved calls and reject extra or missing keys at the application boundary. The resume code checks the call ID and can fall back to the tool name. Name-based decisions become ambiguous when the same tool occurs twice.

## Interpret the outcome

A rejected call can still be followed by a model response explaining what was declined. An approved call can lead to another request for review. Always read the returned record's `Status` and updated `PendingApprovals` before showing a final result. For a mixed decision, inspect the individual entries in `FinalResult.ToolResults`. The overall executed status alone cannot establish whether every tool succeeded.

`NewApprovalLedger(nil)` uses an in-memory store. A positive `ApprovalMeta.TTL` sets an expiration time. A decision attempted after that time returns `ErrApprovalExpired`. A second decision on a completed record returns `ErrApprovalResolved`. Check these with `errors.Is`.

<span id="prevent-a-second-submission-on-next" class="legacy-anchor"></span>

## Prevent a second submission in v0.6.0

Use `ledger.WithAuthorizer(check)` to recheck the signed-in reviewer, current permissions and resource state. Pass the version the reviewer saw to `ledger.DecideVersion(ctx, actionID, version, agent, decisions, reviewer, reason)`. Supply exactly one decision per pending call ID. A competing reviewer receives `ErrApprovalResolved`. Reload the latest record before showing a new proposal.

Memory and file stores claim the version before running any tool. For multiple replicas use `postgres.Approvals{Store: state.Bucket("approvals")}` after `state.Migrate(ctx)` on a `postgres.Store`. Restrict the database role and retention because the stored proposals contain complete transcripts. A custom store must implement `ai.AtomicApprovalStore`. Make the comparison and update one transaction. The file implementation needs exclusive file creation and atomic rename. A crash during the short file update can leave a lock. Reconcile the record and verify every writer has stopped before clearing a stale lock.

Inside the tool, obtain `key, ok := ai.ApprovalEffectKey(ctx)` and use that key as a unique constraint at the destination. Review `Receipts` for the decisions and `FinalResult.ToolResults` for outcomes. Forest persists the tool results before the model continues. A crash during the remote effect can leave the record in `executing` with no receipt. Verify the destination by key before manual recovery. Never blindly reset the proposal. See [idempotency and locks](/docs/reliability-standalone).

## Verify restart and rejection behavior

Run the [ledger regression test](https://github.com/nuulabhq/goforest/blob/v0.6.0/ai/gaps_test.go) from the framework checkout.

```bash
go test -count=1 -v ./ai -run '^TestDurableApprovalLedgerAcrossRestarts$'
```

For a visual walkthrough, open the [approval playground](/playground?tab=ai). For a tool exposed to remote clients, add [MCP permissions](/docs/ai-workflows-mcp/mcp-permissions) independently of your review workflow.
