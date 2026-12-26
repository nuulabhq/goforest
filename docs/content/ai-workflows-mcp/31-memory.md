# Scoped memory and history

Remember a visitor's preference, apply a correction and recover what was true when an earlier recommendation was made.

## Save an explicit preference

A visitor selects “shaded routes” in the application. Persist that choice directly and retrieve it on later visits. Use a namespace for the feature and a user identifier supplied by your authentication layer. An empty user ID would broaden the scope to other records in that namespace.

```go
package example

import (
	"context"
	"errors"
	"strings"

	"github.com/nuulabhq/goforest/memory"
)

type Preferences struct {
	engine *memory.Engine
	scope  memory.Scope
}

func ForVisitor(engine *memory.Engine, userID string) (Preferences, error) {
	if strings.TrimSpace(userID) == "" {
		return Preferences{}, errors.New("visitor required")
	}
	return Preferences{engine: engine, scope: memory.Scope{UserID: userID, Namespace: "trail-preferences"}}, nil
}

func (p Preferences) Save(ctx context.Context, text string) (*memory.AddResult, error) {
	return p.engine.Add(ctx, memory.AddRequest{Scope: p.scope, Text: text, Infer: memory.Bool(false)})
}
func (p Preferences) Relevant(ctx context.Context, query string) ([]memory.Hit, error) {
	return p.engine.Search(ctx, memory.SearchRequest{Scope: p.scope, Query: query, Limit: 3})
}
func (p Preferences) Correct(ctx context.Context, id, text string) (*memory.Item, error) {
	current, err := p.engine.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if current == nil || current.Scope != p.scope {
		return nil, errors.New("preference unavailable")
	}
	return p.engine.Update(ctx, id, text, nil)
}
```

Keep the engine alive across requests. Construct the lightweight wrapper for the current visitor. Attach a [persistent store](/docs/ai-workflows-mcp/memory-stores) when the data needs to survive a restart.

```go
prefs, err := ForVisitor(engine, session.UserID)
if err != nil { return err }
saved, err := prefs.Save(ctx, "Prefers short shaded trails")
if err != nil { return err }
matches, err := prefs.Relevant(ctx, "shaded trails")
```

The new record can appear in `matches`. With no embedder the query depends on lexical overlap. A configured embedder adds vector similarity. Include only relevant preferences in the next request. A visitor’s preferences can guide the order of suggestions, while current [handbook records](/docs/ai-workflows-mcp/retrieval) determine which trails are open.

## Correct a record by its stored ID

```go
if len(saved.Results) > 0 {
    updated, err := prefs.Correct(ctx, saved.Results[0].ID, "Prefers long shaded trails")
    if err != nil { return err }
    return c.OK(updated.Version)
}
```

The correction creates a new version of the same item. Historical queries can recover earlier versions. If the preference must be removed entirely, use the engine’s deletion and retention controls for your chosen store.

## Separate conversation from durable facts

A chat transcript might contain “We normally hike six kilometres, but today we have time for two.” Treating every number in that sentence as a lasting preference gives poor recommendations. Decide which facts the application should keep and how long they should remain valid.

The [agent buffer](/reference/agent#NewBufferMemory) keeps recent messages for a conversation. The [memory engine](/reference/memory#New) stores searchable records with scope, timestamps and revision history. The default engine lives in memory. A persistent store lets the same records survive a process restart.

For an explicit profile setting, save the text directly. A model can help extract facts from a conversation when the user supplies them indirectly. Keep original input and inferred facts distinguishable in your product.

## Test isolation and a correction

Save `memory_test.go` and run `go test -v memory_test.go`. A controlled clock lets the test examine the old and new preference without sleeping. No language model or embedding service is involved.

```go
package example_test

import (
	"testing"
	"time"

	"github.com/nuulabhq/goforest/memory"
)

func TestPreferenceHistory(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	engine := memory.New(memory.Config{Now: func() time.Time { return now }})
	defer engine.Close()

	visitor := memory.Scope{UserID: "alex", Namespace: "trail-preferences"}
	saved, err := engine.Add(ctx, memory.AddRequest{
		Scope: visitor, Text: "Prefers short woodland trails",
		Infer: memory.Bool(false),
	})
	if err != nil || len(saved.Results) != 1 {
		t.Fatalf("add returned %+v, error %v", saved, err)
	}
	id := saved.Results[0].ID
	before := now.Add(time.Minute)
	now = now.Add(time.Hour)
	updated, err := engine.Update(ctx, id, "Prefers long woodland trails", nil)
	if err != nil || updated.ID != id || updated.Version != 2 {
		t.Fatalf("update returned %+v, error %v", updated, err)
	}

	old, err := engine.List(ctx, memory.ListRequest{Scope: visitor, AsOf: &before})
	if err != nil || len(old) != 1 || old[0].Text != "Prefers short woodland trails" {
		t.Fatalf("unexpected history %+v, error %v", old, err)
	}
	hits, err := engine.Search(ctx, memory.SearchRequest{Scope: visitor, Query: "woodland"})
	if err != nil || len(hits) != 1 || hits[0].Text != updated.Text {
		t.Fatalf("unexpected current result %+v, error %v", hits, err)
	}
	other := memory.Scope{UserID: "blair", Namespace: visitor.Namespace}
	hidden, err := engine.Search(ctx, memory.SearchRequest{Scope: other, Query: "woodland"})
	if err != nil || len(hidden) != 0 {
		t.Fatalf("unexpected results for second visitor %+v, error %v", hidden, err)
	}
}
```

The first visitor sees the corrected preference in a current search and the original preference in the historical query. The second visitor sees neither. The live record retains its ID across the update. An archived version records the previous text and its validity interval.

## Choose a scope for each operation

[Scope](/reference/memory#Scope) has four optional fields. Pick them from application context before calling the engine.

| Field | Example | Intended lifetime |
| --- | --- | --- |
| `UserID` | `alex` | Preferences carried between that visitor's sessions |
| `AgentID` | `route-planner` | Knowledge specific to an assistant |
| `RunID` | `outing-42` | Facts about one planning session |
| `Namespace` | `trail-preferences` | A logical partition such as a workspace or collection |

A nonempty field constrains a match. Empty fields leave that dimension open. A query containing only the namespace can match multiple users. `Add` rejects an empty scope, while a list or search can use a broad filter. Require the correct user or workspace scope in the application before exposing reads.

Operations such as `Get(ctx, id)` and `Update(ctx, id, …)` accept an ID directly. Verify the stored scope against the caller's allowed scope before returning or modifying a record. For tools, [memtools.Config](/reference/memory/memtools#Config) can pin configured scope fields with `LockScope` and omit mutation tools with `ReadOnly`.

## Choose between direct storage and inference

With no LLM configured, adding text stores it directly. Setting `Infer: memory.Bool(true)` explicitly in that configuration returns `memory.ErrNoLLM`. With an LLM, inference becomes the default. The engine extracts candidate facts, searches for similar records, then reconciles the candidates with existing facts. Use `Infer: memory.Bool(false)` for a setting the user has already confirmed.

The default extraction limit is 50 facts. Reconciliation considers up to five candidates per retrieval method per fact. Without an embedder, search uses keywords. Adding an embedder lets the engine combine keyword and vector rankings. Start with the defaults, then compare results for paraphrases, rare names and corrected preferences before adjusting weights.

## Debug missing or outdated memories

- `List` defaults to 100 records and `Search` to ten. Use an explicit small limit for the prompt context.
- `AsOf` selects records valid at a particular instant. The start is inclusive and the end exclusive. Use `IncludeInvalid` when auditing all versions.
- `Invalidate` retires a fact without erasing its history. An invalidated item cannot be updated as a current fact. Use `History` to inspect changes.
- For an unexpected empty result, check scope first, then the date and filters. A keyword-only engine cannot reliably connect unrelated wording.

Run the [engine tests](https://github.com/nuulabhq/goforest/blob/v0.7.0/memory/engine_test.go) in the Forest checkout.

```bash
go test -count=1 -v ./memory -run '^Test(ScopeIsolation|ManualUpdateAndInvalidate|WithoutLLMOrEmbedder|HybridRanking)$'
```

Continue with [persistent memory and agent recall](/docs/ai-workflows-mcp/memory-stores) or [retrieval over documents](/docs/ai-workflows-mcp/retrieval).
