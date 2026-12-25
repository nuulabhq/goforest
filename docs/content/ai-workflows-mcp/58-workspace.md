# Give an agent a workspace

Resume an assistant's conversation after recreating the agent, preserve a typed preference and keep longer-lived memory separate from the history of one session.

## Resume an inspection conversation

A ranger starts an inspection on a phone and finishes at the office. Keep one workspace agent for the service, give each inspection a stable session ID and derive the principal from the authenticated application request. A typed state key can remember the selected trail independently of the model’s prose.

```go
package example

import (
	"context"
	"errors"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/workspace"
)

type Inspections struct {
	Agent *workspace.Agent
	Store workspace.SessionStore
}

func OpenInspections(root string, model core.LLM) (*Inspections, error) {
	store := workspace.NewFileSessionStore(root)
	a, err := workspace.NewAgent(workspace.AgentConfig{
		WorkspaceDir: root, Store: store, Model: model, MaxContextMessages: 24,
		Instructions: "Keep a short inspection checklist. Ask about missing observations.",
		MemorySlots: []workspace.MemorySlot{{
			Name: "prefs", Description: "Preferred distance units", Scope: workspace.ByPrincipal,
		}},
	})
	if err != nil {
		return nil, err
	}
	return &Inspections{Agent: a, Store: store}, nil
}

func (s *Inspections) Begin(ctx context.Context, id, principal, trail string) error {
	if id == "" || principal == "" || trail == "" {
		return errors.New("incomplete inspection")
	}
	session, err := s.Agent.GetOrCreateSession(ctx, id, principal)
	if err != nil {
		return err
	}
	if session.Principal != principal {
		return errors.New("different inspection owner")
	}
	key := workspace.DefineState("current_trail", "")
	if err := key.Set(session, trail); err != nil {
		return err
	}
	return s.Store.Save(ctx, session)
}

func (s *Inspections) Reply(ctx context.Context, id, principal, message string) (string, error) {
	session, err := s.Agent.LoadSession(ctx, id)
	if err != nil {
		return "", err
	}
	if principal == "" || session.Principal != principal {
		return "", errors.New("different inspection owner")
	}
	turn, err := s.Agent.RunTurn(ctx, id, principal, message)
	if err != nil {
		return "", err
	}
	return turn.Assistant, nil
}
```

Resolve an authorized inspection ID in your application before calling either method. Use an application-issued identifier and check ownership independently of the message body. `GetOrCreateSession` can return an existing session. A stored principal alone does not authorize a request.

```go
service, err := OpenInspections(cfg.DataDir, model)
if err != nil { return err }
if err := service.Begin(ctx, inspection.ID, ranger.ID, "cedar"); err != nil { return err }
reply, err := service.Reply(ctx, inspection.ID, ranger.ID, "Start the Cedar checklist")
```

On the second device, call `Reply` with the same inspection ID after authorizing the ranger. The workspace loads saved history. The state key remains available even after conversation compaction. If the model needs its value, explicitly place it in the current task or supply it through a scoped tool.

```go
session, err := service.Agent.LoadSession(ctx, inspection.ID)
if err != nil { return err }
trail, err := workspace.DefineState("current_trail", "").Get(session)
```

Serialize the initial state update with other application writes for that inspection. Use a shared store with appropriate consistency if multiple replicas can process turns for the same session.

## Pick the right lifetime

A ranger starts planning an inspection today and finishes tomorrow. The current trail belongs to this conversation. The ranger's preferred distance unit should be available across conversations. Instructions for filing a closure apply to every ranger using the workspace.

| Information | Storage | How the agent uses it |
| --- | --- | --- |
| Operating instructions | `AGENTS.md` and `agent/instructions.md` | Loaded when constructing the agent |
| Optional procedure | `agent/skills/*.md` | Listed by name and read on demand through `load_skill` |
| Current trail | `StateSlot[T]` in a session | Read explicitly by application code |
| Distance unit | `MemorySlot` scoped by principal | Recalled into the turn context and updated with tools |
| What happened on a turn | `TurnRecord` | Keeps the user message, assistant result, steps, usage and timestamps |

Use a stable directory the application can write to. By default [NewAgent](/reference/workspace#NewAgent) uses the current directory, so a worker launched from a different directory can appear to lose its sessions.

## Reopen a saved session

Save this example as `workspace_test.go` and run `go test -v workspace_test.go`. It uses a [fake model](/reference/ai#NewFakeModel) and a temporary directory. Nothing is sent to a provider.

```go
package example_test

import (
	"testing"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/workspace"
)

func TestResumeInspection(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	store := workspace.NewFileSessionStore(root)
	current := workspace.DefineState("current_trail", "")
	open := func(reply string) *workspace.Agent {
		t.Helper()
		a, err := workspace.NewAgent(workspace.AgentConfig{
			WorkspaceDir: root,
			Model: ai.NewFakeModel().RespondText(reply),
			Store: workspace.NewFileSessionStore(root),
		})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}

	first := open("Inspection started")
	session, err := first.GetOrCreateSession(ctx, "trip-17", "north-ranger")
	if err != nil {
		t.Fatal(err)
	}
	if err := current.Set(session, "cedar"); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(ctx, session); err != nil {
		t.Fatal(err)
	}
	if _, err := first.RunTurn(ctx, session.ID, session.Principal, "Start the checklist"); err != nil {
		t.Fatal(err)
	}

	second := open("Inspection complete")
	turn, err := second.RunTurn(ctx, session.ID, session.Principal, "Finish the checklist")
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := second.LoadSession(ctx, session.ID)
	if err != nil {
		t.Fatal(err)
	}
	trail, err := current.Get(reloaded)
	if err != nil || trail != "cedar" || turn.Index != 2 || len(reloaded.Turns) != 2 {
		t.Fatalf("trail=%q turn=%d err=%v", trail, turn.Index, err)
	}
}
```

The second agent loads the first turn and records turn two. `DefineState` supplies the default value when the key is absent. Calling `Set` updates the session object. Saving the session makes the value available to a subsequent load. The fake replies are scripted. To test the actual model input, retain a reference to the fake and inspect its recorded calls.

## Add a preference that follows a user

Configure the following inside `AgentConfig` to let the model manage a slot named `prefs`.

```go
MemorySlots: []workspace.MemorySlot{{
	Name: "prefs",
	Description: "Preferred distance units and report format",
	Scope: workspace.ByPrincipal,
}},
```

The agent registers `prefs__save` and `prefs__remove` for the turn. The default file provider stores entries under `.forest/memory`. It searches keys and values case-insensitively. When nothing matches, it returns all entries in that slot and scope. Keep slots focused to prevent unrelated information from filling the model context.

`ByPrincipal` maps an empty principal to `anonymous`. Use an authenticated identifier for personal memory and enforce session ownership in the application. Existing sessions load by ID, so a caller-provided session ID alone is insufficient to establish ownership. `GlobalScope` deliberately shares one memory space.

## Plan for compaction and concurrent updates

The default file store writes JSON under `.forest/sessions`. One agent serializes turns for the same session. Separate agents or replicas need coordination if they can edit the same record concurrently. A shared filesystem alone does not serialize a load, model call and save across processes.

Once history exceeds `MaxContextMessages`, default 30, the agent keeps half the configured count with a minimum of four recent messages. It asks the model to summarize the older messages together with the previous summary. If summarization fails or returns blank text, it retains the older text as a fallback. Compaction affects the rolling model context. The turn records still need a retention policy.

## Diagnose a lost conversation

A missing file can initialize a new session. A corrupt file causes an error so it can be recovered. Check the workspace path and session ID before attempting a restore. A memory recall error can also fail a turn before a model call.

Run `go test -race ./workspace` to exercise concurrent turns and damaged files. For external integrations see [Connect](/docs/ai-workflows-mcp/connect). Review the output of any tool before enabling it in an agent that persists its turn history.
