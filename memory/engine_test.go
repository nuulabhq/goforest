package memory_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/memory"
	"github.com/nuulabhq/goforest/memory/storetest"
)

// ---------------------------------------------------------------- fakes

// fakeLLM answers extraction and reconciliation prompts with scripted
// functions of the user message.
type fakeLLM struct {
	extract   func(conversation string) string
	reconcile func(prompt string) string
	calls     atomic.Int32
	reconcils atomic.Int32
}

func (f *fakeLLM) GenerateChat(ctx context.Context, msgs []core.Message, _ ...core.Option) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f.calls.Add(1)
	sys, user := msgs[0].Content, msgs[len(msgs)-1].Content
	switch {
	case strings.Contains(sys, "memory extraction engine"):
		return f.extract(user), nil
	case strings.Contains(sys, "long-term memory store"):
		f.reconcils.Add(1)
		if f.reconcile == nil {
			return `{"decisions": []}`, nil
		}
		return f.reconcile(user), nil
	}
	return "", errors.New("unexpected prompt")
}
func (f *fakeLLM) Generate(ctx context.Context, p string, o ...core.Option) (string, error) {
	return f.GenerateChat(ctx, []core.Message{{Role: core.RoleUser, Content: p}}, o...)
}
func (f *fakeLLM) Stream(context.Context, string, ...core.Option) (<-chan string, error) {
	return nil, errors.New("no stream")
}
func (f *fakeLLM) StreamChat(context.Context, []core.Message, ...core.Option) (<-chan string, error) {
	return nil, errors.New("no stream")
}

// factsLLM extracts one fact per line after "user: " (fact text = the line).
func factsLLM() *fakeLLM {
	return &fakeLLM{extract: func(conv string) string {
		var facts []map[string]any
		for _, line := range strings.Split(conv, "\n") {
			if t, ok := strings.CutPrefix(line, "user: "); ok {
				facts = append(facts, map[string]any{"text": t, "categories": []string{"Personal"}, "importance": 0.7})
			}
		}
		b, _ := json.Marshal(map[string]any{"facts": facts})
		return "Sure! Here you go:\n```json\n" + string(b) + "\n```\nLet me know."
	}}
}

// existingID finds the temp id of an existing memory text in a reconcile prompt.
func existingID(t *testing.T, prompt, text string) string {
	t.Helper()
	i := strings.Index(prompt, "EXISTING MEMORIES:\n")
	var list []struct{ ID, Text string }
	rest := prompt[i+len("EXISTING MEMORIES:\n"):]
	rest = rest[:strings.Index(rest, "\n")]
	if err := json.Unmarshal([]byte(rest), &list); err != nil {
		t.Fatalf("bad reconcile prompt: %v\n%s", err, prompt)
	}
	for _, c := range list {
		if c.Text == text {
			return c.ID
		}
	}
	t.Fatalf("existing memory %q not offered to reconcile:\n%s", text, prompt)
	return ""
}

// bowEmbedder embeds text as a hashed bag of words (64 dims), with optional
// fixed vectors for exact texts.
type bowEmbedder struct {
	fixed map[string][]float32
	calls atomic.Int32
}

func (b *bowEmbedder) vec(text string) []float32 {
	if v, ok := b.fixed[text]; ok {
		return v
	}
	v := make([]float32, 64)
	for _, tok := range memory.Tokenize(text) {
		h := fnv.New32a()
		h.Write([]byte(tok))
		v[h.Sum32()%64]++
	}
	return v
}
func (b *bowEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.calls.Add(1)
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = b.vec(t)
	}
	return out, nil
}
func (b *bowEmbedder) EmbedQuery(ctx context.Context, q string) ([]float32, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return b.vec(q), nil
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newClock() *clock { return &clock{t: time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)} }

var ctx = context.Background()

func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func texts(items []memory.Item) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Text
	}
	return out
}

func hitTexts(hits []memory.Hit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.Text
	}
	return out
}

// ---------------------------------------------------------------- stores

func TestInMemoryStoreConformance(t *testing.T) {
	storetest.Run(t, func(t *testing.T) memory.Store { return memory.NewInMemoryStore() })
}

func TestFileStoreConformance(t *testing.T) {
	storetest.Run(t, func(t *testing.T) memory.Store {
		s, err := memory.NewFileStore(t.TempDir())
		mustNoErr(t, err)
		return s
	})
}

func TestFileStorePersistsAndIgnoresAppleDouble(t *testing.T) {
	dir := t.TempDir()
	mustNoErr(t, os.WriteFile(filepath.Join(dir, "._memories.json"), []byte{0, 1, 2}, 0o644))
	mustNoErr(t, os.WriteFile(filepath.Join(dir, "._.memories-1.tmp"), []byte{0}, 0o644))
	mustNoErr(t, os.WriteFile(filepath.Join(dir, ".memories-123.tmp"), []byte("partial"), 0o644))

	s, err := memory.NewFileStore(dir)
	mustNoErr(t, err)
	e := memory.New(memory.Config{Store: s, Embedder: &bowEmbedder{}})
	res, err := e.Add(ctx, memory.AddRequest{Text: "Prefers dark mode", Scope: memory.Scope{UserID: "u1"}})
	mustNoErr(t, err)
	id := res.Results[0].ID

	if _, err := os.Stat(filepath.Join(dir, ".memories-123.tmp")); !os.IsNotExist(err) {
		t.Fatal("stale temp file not removed")
	}
	if _, err := os.Stat(filepath.Join(dir, "._.memories-1.tmp")); err != nil {
		t.Fatal("AppleDouble file must be left alone")
	}

	s2, err := memory.NewFileStore(dir)
	mustNoErr(t, err)
	it, err := s2.Get(ctx, id)
	mustNoErr(t, err)
	if it.Text != "Prefers dark mode" || len(it.Embedding) != 64 {
		t.Fatalf("reloaded item: %+v", it)
	}
	evs, err := s2.Events(ctx, id)
	mustNoErr(t, err)
	if len(evs) != 1 || evs[0].Type != memory.EventAdd {
		t.Fatalf("reloaded events: %+v", evs)
	}

	mustNoErr(t, os.WriteFile(s2.Path(), []byte("{not json"), 0o644))
	if _, err := memory.NewFileStore(dir); err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("corrupt file: %v", err)
	}
}

// ---------------------------------------------------------------- pipeline

func TestAddExtractsFacts(t *testing.T) {
	llm := factsLLM()
	e := memory.New(memory.Config{LLM: llm, Embedder: &bowEmbedder{}})
	alice := memory.Scope{UserID: "alice"}
	res, err := e.Add(ctx, memory.AddRequest{
		Messages:   []memory.Message{{Role: "user", Content: "Is vegetarian"}, {Role: "assistant", Content: "Noted!"}, {Role: "user", Content: "Lives in Paris"}},
		Scope:      alice,
		Metadata:   map[string]any{"source": "onboarding"},
		Categories: []string{"profile"},
	})
	mustNoErr(t, err)
	if len(res.Results) != 2 || res.Results[0].Event != memory.EventAdd || res.Results[0].Text != "Is vegetarian" || res.Results[1].Text != "Lives in Paris" {
		t.Fatalf("results: %+v", res.Results)
	}
	if llm.reconcils.Load() != 0 {
		t.Fatal("reconcile must be skipped when nothing similar exists")
	}
	it, err := e.Get(ctx, res.Results[0].ID)
	mustNoErr(t, err)
	if it.UserID != "alice" || it.Importance != 0.7 || it.Metadata["source"] != "onboarding" ||
		strings.Join(it.Categories, ",") != "personal,profile" || it.Version != 1 || !it.Current() {
		t.Fatalf("item: %+v", it)
	}
	evs, err := e.History(ctx, it.ID)
	mustNoErr(t, err)
	if len(evs) != 1 || evs[0].Type != memory.EventAdd {
		t.Fatalf("history: %+v", evs)
	}

	// Empty extraction adds nothing.
	llm.extract = func(string) string { return `{"facts": []}` }
	res, err = e.Add(ctx, memory.AddRequest{Text: "hi there", Scope: alice})
	mustNoErr(t, err)
	if len(res.Results) != 0 {
		t.Fatalf("expected no changes, got %+v", res.Results)
	}
}

func TestAddUpdateKeepsVersions(t *testing.T) {
	clk := newClock()
	llm := factsLLM()
	e := memory.New(memory.Config{LLM: llm, Embedder: &bowEmbedder{}, Now: clk.Now})
	bob := memory.Scope{UserID: "bob"}
	first, err := e.Add(ctx, memory.AddRequest{Text: "Likes pizza", Scope: bob})
	mustNoErr(t, err)
	id := first.Results[0].ID
	t0 := clk.Now()

	clk.Advance(48 * time.Hour)
	llm.reconcile = func(p string) string {
		return fmt.Sprintf(`{"decisions":[{"fact":0,"event":"UPDATE","id":%q,"text":"Likes pepperoni pizza"}]}`, existingID(t, p, "Likes pizza"))
	}
	res, err := e.Add(ctx, memory.AddRequest{Text: "Pepperoni is my favourite pizza", Scope: bob})
	mustNoErr(t, err)
	if len(res.Results) != 1 || res.Results[0].Event != memory.EventUpdate || res.Results[0].ID != id ||
		res.Results[0].Text != "Likes pepperoni pizza" || res.Results[0].PreviousText != "Likes pizza" {
		t.Fatalf("results: %+v", res.Results)
	}
	it, err := e.Get(ctx, id)
	mustNoErr(t, err)
	if it.Text != "Likes pepperoni pizza" || it.Version != 2 || !it.ValidFrom.Equal(clk.Now()) {
		t.Fatalf("updated item: %+v", it)
	}

	all, err := e.List(ctx, memory.ListRequest{Scope: bob, IncludeInvalid: true})
	mustNoErr(t, err)
	if len(all) != 2 {
		t.Fatalf("want live + archived version, got %v", texts(all))
	}
	var arch memory.Item
	for _, x := range all {
		if x.ID != id {
			arch = x
		}
	}
	if arch.VersionOf != id || arch.SupersededBy != id || arch.Text != "Likes pizza" || arch.ValidTo == nil || arch.Current() {
		t.Fatalf("archived version: %+v", arch)
	}

	// Point-in-time: before the update the old wording was valid.
	at := t0.Add(time.Hour)
	hits, err := e.Search(ctx, memory.SearchRequest{Query: "pizza", Scope: bob, AsOf: &at})
	mustNoErr(t, err)
	if strings.Join(hitTexts(hits), "|") != "Likes pizza" {
		t.Fatalf("as_of search: %v", hitTexts(hits))
	}
	hits, err = e.Search(ctx, memory.SearchRequest{Query: "pizza", Scope: bob})
	mustNoErr(t, err)
	if strings.Join(hitTexts(hits), "|") != "Likes pepperoni pizza" {
		t.Fatalf("current search: %v", hitTexts(hits))
	}

	evs, err := e.History(ctx, id)
	mustNoErr(t, err)
	if len(evs) != 2 || evs[0].Type != memory.EventAdd || evs[1].Type != memory.EventUpdate ||
		evs[1].OldText != "Likes pizza" || evs[1].NewText != "Likes pepperoni pizza" || evs[1].RelatedID != arch.ID {
		t.Fatalf("history: %+v", evs)
	}

	// Delete removes the archived version and the history too.
	mustNoErr(t, e.Delete(ctx, id))
	if _, err := e.Get(ctx, arch.ID); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("archived version survived delete: %v", err)
	}
	if _, err := e.History(ctx, id); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("history after delete: %v", err)
	}
}

func TestAddInvalidateKeepsHistory(t *testing.T) {
	clk := newClock()
	llm := factsLLM()
	e := memory.New(memory.Config{LLM: llm, Embedder: &bowEmbedder{}, Now: clk.Now})
	u := memory.Scope{UserID: "carol", AgentID: "travel"}
	first, err := e.Add(ctx, memory.AddRequest{Text: "Lives in Paris", Scope: u})
	mustNoErr(t, err)
	parisID := first.Results[0].ID
	t0 := clk.Now()

	clk.Advance(30 * 24 * time.Hour)
	llm.reconcile = func(p string) string {
		return fmt.Sprintf("```\n{\"decisions\":[{\"fact\":\"0\",\"event\":\"delete\",\"id\":%s,\"reason\":\"moved\"}]}\n```", existingID(t, p, "Lives in Paris"))
	}
	res, err := e.Add(ctx, memory.AddRequest{Text: "Lives in Lisbon", Scope: u})
	mustNoErr(t, err)
	if len(res.Results) != 2 || res.Results[0].Event != memory.EventAdd || res.Results[1].Event != memory.EventInvalidate ||
		res.Results[1].ID != parisID || res.Results[1].SupersededBy != res.Results[0].ID {
		t.Fatalf("results: %+v", res.Results)
	}
	lisbonID := res.Results[0].ID

	cur, err := e.List(ctx, memory.ListRequest{Scope: u})
	mustNoErr(t, err)
	if strings.Join(texts(cur), "|") != "Lives in Lisbon" {
		t.Fatalf("current: %v", texts(cur))
	}
	paris, err := e.Get(ctx, parisID)
	mustNoErr(t, err)
	if paris.Current() || paris.SupersededBy != lisbonID || !paris.ValidTo.Equal(clk.Now()) {
		t.Fatalf("invalidated: %+v", paris)
	}
	evs, err := e.History(ctx, parisID)
	mustNoErr(t, err)
	if len(evs) != 2 || evs[1].Type != memory.EventInvalidate || evs[1].RelatedID != lisbonID || evs[1].Reason != "moved" {
		t.Fatalf("history: %+v", evs)
	}

	at := t0.Add(24 * time.Hour)
	hits, err := e.Search(ctx, memory.SearchRequest{Query: "where does she live", Scope: u, AsOf: &at})
	mustNoErr(t, err)
	if len(hits) != 1 || hits[0].ID != parisID {
		t.Fatalf("as_of: %v", hitTexts(hits))
	}
	hits, err = e.Search(ctx, memory.SearchRequest{Query: "lives", Scope: u, IncludeInvalid: true})
	mustNoErr(t, err)
	if len(hits) != 2 {
		t.Fatalf("include_invalid: %v", hitTexts(hits))
	}
	// Superseded memories cannot be edited.
	if _, err := e.Update(ctx, parisID, "Lives in Rome", nil); !errors.Is(err, memory.ErrInvalid) {
		t.Fatalf("update superseded: %v", err)
	}
}

func TestAddNoopAndHallucinatedIDs(t *testing.T) {
	llm := factsLLM()
	e := memory.New(memory.Config{LLM: llm, Embedder: &bowEmbedder{}})
	u := memory.Scope{UserID: "dan"}
	_, err := e.Add(ctx, memory.AddRequest{Text: "Has a dog named Rex", Scope: u})
	mustNoErr(t, err)

	// Exact duplicate: NOOP without asking the LLM to reconcile.
	res, err := e.Add(ctx, memory.AddRequest{Text: "has a dog  named rex", Scope: u})
	mustNoErr(t, err)
	if len(res.Results) != 1 || res.Results[0].Event != memory.EventNoop || llm.reconcils.Load() != 0 {
		t.Fatalf("dup: %+v (reconcile calls %d)", res.Results, llm.reconcils.Load())
	}

	// LLM says NOOP for a paraphrase.
	llm.reconcile = func(p string) string {
		return fmt.Sprintf(`{"decisions":[{"fact":0,"event":"NONE","id":%q}]}`, existingID(t, p, "Has a dog named Rex"))
	}
	res, err = e.Add(ctx, memory.AddRequest{Text: "Owns a dog, Rex", Scope: u})
	mustNoErr(t, err)
	if len(res.Results) != 1 || res.Results[0].Event != memory.EventNoop || res.Results[0].Text != "Has a dog named Rex" {
		t.Fatalf("noop: %+v", res.Results)
	}

	// An unknown id falls back to ADD; trailing prose is ignored.
	llm.reconcile = func(string) string {
		return `{"decisions":[{"fact":0,"event":"UPDATE","id":"99","text":"bogus"}]} I hope this helps {`
	}
	res, err = e.Add(ctx, memory.AddRequest{Text: "Dog Rex is 3 years old", Scope: u})
	mustNoErr(t, err)
	if len(res.Results) != 1 || res.Results[0].Event != memory.EventAdd || res.Results[0].Text != "Dog Rex is 3 years old" {
		t.Fatalf("fallback: %+v", res.Results)
	}
	all, _ := e.List(ctx, memory.ListRequest{Scope: u})
	if len(all) != 2 {
		t.Fatalf("memories: %v", texts(all))
	}
}

func TestExtractionRetriesOnBadJSON(t *testing.T) {
	n := 0
	llm := &fakeLLM{extract: func(string) string {
		n++
		if n == 1 {
			return "I think the user likes tea."
		}
		return `["Likes tea"]`
	}}
	e := memory.New(memory.Config{LLM: llm})
	res, err := e.Add(ctx, memory.AddRequest{Text: "I like tea", Scope: memory.Scope{UserID: "x"}})
	mustNoErr(t, err)
	if n != 2 || len(res.Results) != 1 || res.Results[0].Text != "Likes tea" {
		t.Fatalf("n=%d results=%+v", n, res.Results)
	}

	llm.extract = func(string) string { return "no json here" }
	if _, err := e.Add(ctx, memory.AddRequest{Text: "x", Scope: memory.Scope{UserID: "x"}}); err == nil {
		t.Fatal("expected extraction error")
	}
}

func TestScopeIsolation(t *testing.T) {
	e := memory.New(memory.Config{LLM: factsLLM(), Embedder: &bowEmbedder{}})
	alice := memory.Scope{UserID: "alice"}
	bob := memory.Scope{UserID: "bob"}
	aliceBot := memory.Scope{UserID: "alice", AgentID: "bot"}
	for _, x := range []struct {
		s memory.Scope
		t string
	}{{alice, "Favourite color is blue"}, {bob, "Favourite color is red"}, {aliceBot, "Favourite color for the bot is green"}} {
		_, err := e.Add(ctx, memory.AddRequest{Text: x.t, Scope: x.s, Infer: memory.Bool(false)})
		mustNoErr(t, err)
	}
	hits, err := e.Search(ctx, memory.SearchRequest{Query: "favourite color", Scope: bob})
	mustNoErr(t, err)
	if strings.Join(hitTexts(hits), "|") != "Favourite color is red" {
		t.Fatalf("bob: %v", hitTexts(hits))
	}
	hits, err = e.Search(ctx, memory.SearchRequest{Query: "favourite color", Scope: alice})
	mustNoErr(t, err)
	if len(hits) != 2 {
		t.Fatalf("alice (all agents): %v", hitTexts(hits))
	}
	hits, err = e.Search(ctx, memory.SearchRequest{Query: "favourite color", Scope: aliceBot})
	mustNoErr(t, err)
	if len(hits) != 1 || hits[0].AgentID != "bot" {
		t.Fatalf("alice+bot: %v", hitTexts(hits))
	}

	if err := e.DeleteAll(ctx, memory.Scope{}); !errors.Is(err, memory.ErrInvalid) {
		t.Fatalf("DeleteAll with empty scope: %v", err)
	}
	mustNoErr(t, e.DeleteAll(ctx, alice))
	left, _ := e.List(ctx, memory.ListRequest{})
	if strings.Join(texts(left), "|") != "Favourite color is red" {
		t.Fatalf("after DeleteAll(alice): %v", texts(left))
	}
	if _, err := e.Add(ctx, memory.AddRequest{Text: "x"}); !errors.Is(err, memory.ErrInvalid) {
		t.Fatalf("add without scope: %v", err)
	}
}

func TestHybridRanking(t *testing.T) {
	q := []float32{1, 0, 0, 0}
	emb := &bowEmbedder{fixed: map[string][]float32{
		"what should I cook tonight":         q,
		"Enjoys Italian cuisine":             {0.95, 0.3, 0, 0}, // semantic match, no shared words
		"Wants to cook more often at night":  {0, 0, 1, 0},      // keyword match only
		"Likes to cook Italian food tonight": {0.9, 0.2, 0, 0},  // both
		"Plays tennis on Sundays":            {0, 0, 0, 1},      // neither
	}}
	clk := newClock()
	e := memory.New(memory.Config{Embedder: emb, Now: clk.Now})
	u := memory.Scope{UserID: "eve"}
	for _, txt := range []string{"Enjoys Italian cuisine", "Wants to cook more often at night", "Likes to cook Italian food tonight", "Plays tennis on Sundays"} {
		_, err := e.Add(ctx, memory.AddRequest{Text: txt, Scope: u})
		mustNoErr(t, err)
	}
	hits, err := e.Search(ctx, memory.SearchRequest{Query: "what should I cook tonight", Scope: u, Limit: 3})
	mustNoErr(t, err)
	if len(hits) != 3 || hits[0].Text != "Likes to cook Italian food tonight" {
		t.Fatalf("ranking: %v", hitTexts(hits))
	}
	if hits[0].VectorScore == 0 || hits[0].KeywordScore == 0 {
		t.Fatalf("top hit should match both lists: %+v", hits[0])
	}
	for _, h := range hits {
		if h.Text == "Plays tennis on Sundays" {
			t.Fatalf("irrelevant memory outranked relevant ones: %v", hitTexts(hits))
		}
		if h.Score <= 0 || h.Score > 1 {
			t.Fatalf("score out of range: %v", h.Score)
		}
	}
	// Threshold trims weak hits.
	strong, err := e.Search(ctx, memory.SearchRequest{Query: "what should I cook tonight", Scope: u, Threshold: hits[0].Score - 1e-9})
	mustNoErr(t, err)
	if len(strong) != 1 {
		t.Fatalf("threshold: %v", hitTexts(strong))
	}
	// Metadata and category filters apply to search.
	if _, err := e.Search(ctx, memory.SearchRequest{Scope: u}); !errors.Is(err, memory.ErrInvalid) {
		t.Fatalf("empty query: %v", err)
	}
}

func TestRecencyAndImportanceBreakTies(t *testing.T) {
	clk := newClock()
	e := memory.New(memory.Config{Now: clk.Now, RecencyWeight: 0.5})
	u := memory.Scope{UserID: "f"}
	old, err := e.Add(ctx, memory.AddRequest{Text: "Project deadline is Friday", Scope: u})
	mustNoErr(t, err)
	clk.Advance(90 * 24 * time.Hour)
	recent, err := e.Add(ctx, memory.AddRequest{Text: "Project deadline is Monday", Scope: u})
	mustNoErr(t, err)
	hits, err := e.Search(ctx, memory.SearchRequest{Query: "project deadline", Scope: u})
	mustNoErr(t, err)
	if len(hits) != 2 || hits[0].ID != recent.Results[0].ID || hits[1].ID != old.Results[0].ID {
		t.Fatalf("recency: %v", hitTexts(hits))
	}

	e2 := memory.New(memory.Config{Now: clk.Now, ImportanceWeight: 0.5})
	_, err = e2.Add(ctx, memory.AddRequest{Text: "Allergy note: mild", Scope: u, Importance: 0.2})
	mustNoErr(t, err)
	_, err = e2.Add(ctx, memory.AddRequest{Text: "Allergy note: severe", Scope: u, Importance: 0.95})
	mustNoErr(t, err)
	hits, err = e2.Search(ctx, memory.SearchRequest{Query: "allergy note", Scope: u})
	mustNoErr(t, err)
	if len(hits) != 2 || hits[0].Text != "Allergy note: severe" {
		t.Fatalf("importance: %v", hitTexts(hits))
	}
}

func TestWithoutLLMOrEmbedder(t *testing.T) {
	e := memory.New(memory.Config{})
	u := memory.Scope{UserID: "g", Namespace: "notes"}
	if _, err := e.Add(ctx, memory.AddRequest{Text: "x", Scope: u, Infer: memory.Bool(true)}); !errors.Is(err, memory.ErrNoLLM) {
		t.Fatalf("infer without LLM: %v", err)
	}
	res, err := e.Add(ctx, memory.AddRequest{
		Messages: []memory.Message{{Role: "system", Content: "be nice"}, {Role: "user", Content: "Remember the wifi password is hunter2"}, {Role: "assistant", Content: "Saved."}},
		Scope:    u,
	})
	mustNoErr(t, err)
	if len(res.Results) != 2 {
		t.Fatalf("raw add should store user and assistant messages: %+v", res.Results)
	}
	hits, err := e.Search(ctx, memory.SearchRequest{Query: "wifi password", Scope: u})
	mustNoErr(t, err)
	if len(hits) != 1 || !strings.Contains(hits[0].Text, "hunter2") || hits[0].Metadata["role"] != "user" {
		t.Fatalf("keyword-only search: %+v", hits)
	}
}

func TestManualUpdateAndInvalidate(t *testing.T) {
	clk := newClock()
	emb := &bowEmbedder{}
	e := memory.New(memory.Config{Embedder: emb, Now: clk.Now})
	u := memory.Scope{AgentID: "support-bot"}
	res, err := e.Add(ctx, memory.AddRequest{Text: "Escalate billing issues to Sam", Scope: u})
	mustNoErr(t, err)
	id := res.Results[0].ID
	clk.Advance(time.Hour)

	it, err := e.Update(ctx, id, "", map[string]any{"team": "billing"})
	mustNoErr(t, err)
	if it.Version != 1 || it.Metadata["team"] != "billing" {
		t.Fatalf("metadata-only update: %+v", it)
	}
	it, err = e.Update(ctx, id, "Escalate billing issues to Priya", nil)
	mustNoErr(t, err)
	if it.Version != 2 || it.Text != "Escalate billing issues to Priya" || it.Metadata["team"] != "billing" {
		t.Fatalf("text update: %+v", it)
	}
	stored, _ := e.Get(ctx, id)
	if Cos := memory.Cosine(stored.Embedding, emb.vec("Escalate billing issues to Priya")); Cos < 0.999 {
		t.Fatalf("embedding not refreshed (cos %v)", Cos)
	}
	evs, _ := e.History(ctx, id)
	if len(evs) != 3 {
		t.Fatalf("history: %+v", evs)
	}
	if _, err := e.Update(ctx, "nope", "x", nil); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("update missing: %v", err)
	}
	if _, err := e.Update(ctx, id, "", nil); !errors.Is(err, memory.ErrInvalid) {
		t.Fatalf("empty update: %v", err)
	}

	inv, err := e.Invalidate(ctx, id, "Priya left")
	mustNoErr(t, err)
	if inv.Current() {
		t.Fatal("still current")
	}
	if cur, _ := e.List(ctx, memory.ListRequest{Scope: u}); len(cur) != 0 {
		t.Fatalf("invalidated memory still listed: %v", texts(cur))
	}
}

func TestContextCancellation(t *testing.T) {
	e := memory.New(memory.Config{LLM: factsLLM(), Embedder: &bowEmbedder{}})
	c, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := e.Add(c, memory.AddRequest{Text: "x", Scope: memory.Scope{UserID: "h"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("add: %v", err)
	}
	if _, err := e.Search(c, memory.SearchRequest{Query: "x", Scope: memory.Scope{UserID: "h"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("search: %v", err)
	}
}

func TestConcurrentAddsSameScope(t *testing.T) {
	llm := factsLLM()
	llm.reconcile = func(p string) string { return `{"decisions": []}` }
	e := memory.New(memory.Config{LLM: llm, Embedder: &bowEmbedder{}})
	u := memory.Scope{UserID: "race"}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Half the goroutines add the same fact: exact duplicates must collapse.
			txt := fmt.Sprintf("Fact %d", i)
			if i%2 == 0 {
				txt = "Shared fact"
			}
			_, err := e.Add(ctx, memory.AddRequest{Text: txt, Scope: u})
			if err != nil {
				t.Error(err)
			}
			_, _ = e.Search(ctx, memory.SearchRequest{Query: "fact", Scope: u})
		}(i)
	}
	wg.Wait()
	all, err := e.List(ctx, memory.ListRequest{Scope: u})
	mustNoErr(t, err)
	if len(all) != 9 {
		t.Fatalf("want 8 distinct + 1 shared, got %d: %v", len(all), texts(all))
	}
}

func TestParseJSON(t *testing.T) {
	var v struct{ A int }
	for _, in := range []string{
		`{"A": 1}`,
		"```json\n{\"A\": 1}\n```",
		"Here it is: {\"A\": 1} -- hope that helps {",
		"[note] {\"A\": 1}",
	} {
		v.A = 0
		if err := memory.ParseJSON(in, &v); err != nil || v.A != 1 {
			t.Errorf("ParseJSON(%q) = %v, %v", in, v.A, err)
		}
	}
	if err := memory.ParseJSON("nothing", &v); err == nil {
		t.Error("expected error")
	}
}

func TestInvalidateSeveralWithReasons(t *testing.T) {
	llm := factsLLM()
	e := memory.New(memory.Config{LLM: llm})
	u := memory.Scope{UserID: "ivan"}
	a, _ := e.Add(ctx, memory.AddRequest{Text: "Works at Acme", Scope: u, Infer: memory.Bool(false)})
	b, _ := e.Add(ctx, memory.AddRequest{Text: "Commutes to Acme by bike", Scope: u, Infer: memory.Bool(false)})
	llm.reconcile = func(p string) string {
		ia, ib := existingID(t, p, "Works at Acme"), existingID(t, p, "Commutes to Acme by bike")
		return fmt.Sprintf(`{"decisions":[
			{"fact":0,"event":"INVALIDATE","id":"77","reason":"bogus"},
			{"fact":0,"event":"INVALIDATE","id":%q,"reason":"changed job"},
			{"fact":0,"event":"INVALIDATE","id":%q,"reason":"changed job"},
			{"fact":0,"event":"INVALIDATE","id":%q,"reason":"new office is remote"}]}`, ia, ia, ib)
	}
	res, err := e.Add(ctx, memory.AddRequest{Text: "Left Acme and now works remotely for Initech", Scope: u})
	mustNoErr(t, err)
	if len(res.Results) != 3 {
		t.Fatalf("want ADD + 2 INVALIDATE, got %+v", res.Results)
	}
	for _, c := range []struct{ id, reason string }{{a.Results[0].ID, "changed job"}, {b.Results[0].ID, "new office is remote"}} {
		evs, _ := e.History(ctx, c.id)
		if len(evs) != 2 || evs[1].Reason != c.reason || evs[1].RelatedID != res.Results[0].ID {
			t.Fatalf("history of %s: %+v", c.id, evs)
		}
	}
}
