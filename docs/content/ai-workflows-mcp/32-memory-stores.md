# Memory stores and agent recall

Reload a saved preference after a restart and verify that an agent receives it in the next conversation.

## Open memory once and scope recall per conversation

A returning visitor should see recommendations influenced by saved preferences without having to repeat them. Open a persistent store when your process starts. For each new conversation, attach an agent-memory adapter with the authenticated user’s scope. This example only reads existing memories during chat. The [preference form](/docs/ai-workflows-mcp/memory) owns writes.

```go
package example

import (
	"context"
	"errors"

	"github.com/nuulabhq/goforest/agent"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/memory"
	"github.com/nuulabhq/goforest/memory/agentmem"
)

func OpenPreferences(dir string, embedder core.Embedder) (*memory.Engine, error) {
	store, err := memory.NewFileStore(dir)
	if err != nil {
		return nil, err
	}
	return memory.New(memory.Config{Store: store, Embedder: embedder}), nil
}
func Recommend(ctx context.Context, engine *memory.Engine, model core.LLM, userID, question string) (*agent.RunResult, error) {
	if userID == "" {
		return nil, errors.New("visitor required")
	}
	recall, err := agentmem.New(agentmem.Config{
		Memory: engine, Scope: memory.Scope{UserID: userID, Namespace: "trail-preferences"},
		Limit: 3, DisableStore: true,
	})
	if err != nil {
		return nil, err
	}
	guide := agent.New(model, nil, agent.WithMemory(recall), agent.WithMaxIterations(3))
	return recall.Run(ctx, guide, question)
}
```

Use a directory on a persistent volume and configure access to the data according to the application’s privacy requirements. Start with nil for the embedder if keyword search is sufficient. Close the engine during service shutdown.

```go
engine, err := OpenPreferences(cfg.PreferenceDir, embedder)
if err != nil { return err }
defer engine.Close()
result, err := Recommend(ctx, engine, model, visitorID, "Suggest shaded trails")
```

The adapter can supply up to three matching records to the conversation. For “Prefers shaded trails,” the guide has a reason to favor Cedar over an exposed trail. It still needs a reliable source for actual trail conditions. Attach an authorized [lookup tool](/docs/ai-workflows-mcp/tools) or retrieve the current records before asking for a recommendation.

## Check recall independently of wording

If a response ignores the preference, inspect `recall.Recall()` immediately after `recall.Run` in the same request. Record counts, elapsed time and a request identifier. Avoid logging the visitor’s full saved history.

```go
reply, err := recall.Run(ctx, guide, question)
if err != nil { return nil, err }
slog.InfoContext(ctx, "preference recall", "matches", len(recall.Recall()))
return reply, nil
```

Zero matches can mean a different namespace, a new storage directory after deployment or insufficient text overlap. Test lookup directly against the reopened engine before debugging the prompt.

## Choose where records live

Forest separates a memory engine's behavior from its storage. An application can keep using [memory.Memory](/reference/memory#Memory) while changing how records survive restarts. Choose a store based on how many processes need to share state and whether queries need embedding search.

| Choice | How to configure it | Operational boundary |
| --- | --- | --- |
| In-memory | `memory.New(memory.Config{})` | Records live inside that engine. Useful for unit tests. |
| File | `memory.NewFileStore(dir)` passed as `Config.Store` | A single process rewrites a JSON snapshot on each write. |
| PostgreSQL | [pgstore.New](/reference/memory/pgstore#New) passed as `Config.Store` | Shared persistent records, migrations and vector configuration. |
| Mem0 | [mem0.New](/reference/memory/mem0#New) | A separate implementation of the memory interface that calls an external service. |

For a local command-line assistant, a file store is enough to demonstrate the full read path. The test below first saves a preference. It then disposes of the original engine, reopens the directory, and uses the next task to retrieve the preference.

## Test a restart and a new conversation

Save `recall_test.go` and run `go test -v recall_test.go` from your module. The test uses a temporary directory and a scripted reply. The key assertions inspect the retrieved records and the actual model input, so a convincing hard-coded reply cannot hide broken recall.

```go
package example_test

import (
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/agent"
	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/memory"
	"github.com/nuulabhq/goforest/memory/agentmem"
)

func TestRecallAfterRestart(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	open := func() *memory.Engine {
		store, err := memory.NewFileStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		return memory.New(memory.Config{Store: store})
	}
	visitor := memory.Scope{UserID: "riley", Namespace: "outing"}
	first := open()
	fact := "Prefers shaded trails"
	if _, err := first.Add(ctx, memory.AddRequest{Scope: visitor, Text: fact}); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := open()
	defer reopened.Close()
	recall, err := agentmem.New(agentmem.Config{
		Memory: reopened, Scope: visitor, Limit: 2, DisableStore: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	model := ai.NewFakeModel().RespondText(
		`{"action":"final_answer","action_input":"Try the shaded Cedar path."}`)
	guide := agent.New(model, nil, agent.WithMemory(recall))
	if _, err := recall.Run(ctx, guide, "Suggest shaded trails"); err != nil {
		t.Fatal(err)
	}
	hits := recall.Recall()
	if len(hits) != 1 || hits[0].Text != fact {
		t.Fatalf("unexpected recall %+v", hits)
	}
	for _, message := range model.LastCall().Messages {
		if strings.Contains(message.Content, fact) {
			return
		}
	}
	t.Fatal("stored preference was absent from the model request")
}
```

Expect `PASS: TestRecallAfterRestart`. In the second phase `DisableStore: true` keeps the test focused on reading the original record. It also prevents this new conversation from changing the saved preference while the test checks it.

## Understand the two memory layers

[agentmem.New](/reference/memory/agentmem#New) combines a short conversation buffer with long-term recall. The default short-term buffer holds 20 messages. Recall injects at most five matches unless you change `Limit`. Give the adapter a nonempty scope and a long-term memory implementation.

Call `recall.Run(ctx, guide, question)` when the current question should guide retrieval. The wrapper primes recall before the agent constructs its first model request. When managing the lifecycle yourself, use `Prime` before running the agent and decide whether a recall failure should stop that workflow. The wrapper reports recall failures through `OnError` and continues. Set that callback if a missing preference affects your application.

The adapter can also save conversations. When enabled, plan for unfinished turns and invoke `Flush(ctx)` before shutting down. `Clear` clears the adapter's short-term conversation, pending messages and current recall state. A subsequent search can still find long-term records. Implement any user-requested deletion against the underlying memory service as a separate, authorized operation.

## Move to shared storage

A file store writes `memories.json` through a temporary file and rename. Each process has its own in-memory copy. Multiple writers independently rewriting that file can lose changes. Use a shared store when scaling across processes.

For PostgreSQL, configure [pgstore.Config](/reference/memory/pgstore#Config) before creating the table. An existing `Pool` takes precedence over `URL` and remains owned by the caller. The default table is `forest_memories` with a separate events table. Positive `Dimensions` creates a fixed vector dimension with an HNSW index. Zero selects an unindexed vector column. Choose the embedding model and dimensions together. Changing the setting later requires a schema and data migration plan.

For deployment configuration, `memconfig.FromEnv()` reads settings such as `FOREST_MEMORY_BACKEND` and `FOREST_MEMORY_STORE`. [memconfig.Open](/reference/memory/memconfig#Open) returns the memory interface, a cleanup function and an error. Check the error before registering cleanup. Verify the deployed store with a write, a fresh read and an isolated second user.

## Verify storage and scope behavior

From the repository root, run the file, adapter and tool tests.

```bash
go test -count=1 -v ./memory ./memory/agentmem ./memory/memtools -run '^Test(FileStoreConformance|AgentRecallsAndStores|FlushStoresUnfinishedTurn|LockedScopeAndReadOnly)$'
```

For a custom store, [storetest.Run](/reference/memory/storetest#Run) exercises round trips, temporal reads, concurrent access and deletion. Use an isolated store for each subtest. Review [scoped memory](/docs/ai-workflows-mcp/memory) before exposing records to more than one user.
