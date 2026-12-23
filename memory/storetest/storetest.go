// Package storetest is a conformance suite for memory.Store implementations.
//
//	func TestMyStore(t *testing.T) {
//		storetest.Run(t, func(t *testing.T) memory.Store { return newMyStore(t) })
//	}
package storetest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/memory"
)

// Run runs every conformance test. newStore must return an empty store (or
// one whose existing data never shares the random scopes used here).
func Run(t *testing.T, newStore func(t *testing.T) memory.Store) {
	tests := []struct {
		name string
		fn   func(t *testing.T, s memory.Store)
	}{
		{"RoundTrip", testRoundTrip},
		{"NotFound", testNotFound},
		{"ListFilters", testListFilters},
		{"Temporal", testTemporal},
		{"SearchVector", testSearchVector},
		{"SearchKeyword", testSearchKeyword},
		{"EventsAndDelete", testEventsAndDelete},
		{"DeleteScope", testDeleteScope},
		{"Concurrent", testConcurrent},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newStore(t)
			t.Cleanup(func() { _ = s.Close() })
			tc.fn(t, s)
		})
	}
}

var seq struct {
	sync.Mutex
	n int
}

func uniq(prefix string) string {
	seq.Lock()
	defer seq.Unlock()
	seq.n++
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), seq.n)
}

var base = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

func item(scope memory.Scope, text string, emb []float32, updated time.Time) memory.Item {
	return memory.Item{
		ID: memory.NewID(), Text: text, Scope: scope, Hash: memory.TextHash(text),
		Importance: 0.5, Embedding: emb, Version: 1,
		CreatedAt: updated, UpdatedAt: updated, ValidFrom: updated,
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func ids(items []memory.Item) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.ID
	}
	return out
}

func scoredIDs(s []memory.Scored) []string {
	out := make([]string, len(s))
	for i, it := range s {
		out[i] = it.Item.ID
	}
	return out
}

func eq(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func testRoundTrip(t *testing.T, s memory.Store) {
	ctx := context.Background()
	scope := memory.Scope{UserID: uniq("u"), AgentID: "a1", RunID: "r1", Namespace: "ns"}
	it := item(scope, "Likes green tea", []float32{0.1, 0.2, 0.3}, base)
	it.Categories = []string{"food", "preferences"}
	it.Metadata = map[string]any{"source": "chat", "n": float64(3)}
	it.Importance = 0.8
	until := base.Add(time.Hour)
	it.ValidTo = &until
	it.SupersededBy = "other"
	it.VersionOf = "parent"
	it.Version = 2
	must(t, s.Apply(ctx, []memory.Item{it}, nil))

	got, err := s.Get(ctx, it.ID)
	must(t, err)
	if got.Text != it.Text || got.Scope != scope || got.Importance != 0.8 || got.Hash != it.Hash ||
		got.SupersededBy != "other" || got.VersionOf != "parent" || got.Version != 2 {
		t.Fatalf("round trip mismatch: %+v", got)
	}
	if !got.CreatedAt.Equal(base) || !got.UpdatedAt.Equal(base) || !got.ValidFrom.Equal(base) || got.ValidTo == nil || !got.ValidTo.Equal(until) {
		t.Fatalf("times mismatch: %+v", got)
	}
	if len(got.Categories) != 2 || got.Categories[0] != "food" || got.Categories[1] != "preferences" {
		t.Fatalf("categories: %v", got.Categories)
	}
	if got.Metadata["source"] != "chat" || got.Metadata["n"] != float64(3) {
		t.Fatalf("metadata: %v", got.Metadata)
	}
	if len(got.Embedding) != 3 || got.Embedding[1] != 0.2 {
		t.Fatalf("embedding: %v", got.Embedding)
	}

	// Upsert replaces.
	it.Text = "Likes black tea"
	it.ValidTo = nil
	must(t, s.Apply(ctx, []memory.Item{it}, nil))
	got, err = s.Get(ctx, it.ID)
	must(t, err)
	if got.Text != "Likes black tea" || got.ValidTo != nil {
		t.Fatalf("upsert: %+v", got)
	}
	// Mutating the returned value must not change the store.
	got.Text = "mutated"
	again, _ := s.Get(ctx, it.ID)
	if again.Text != "Likes black tea" {
		t.Fatal("store returned shared state")
	}
}

func testNotFound(t *testing.T, s memory.Store) {
	ctx := context.Background()
	if _, err := s.Get(ctx, memory.NewID()); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Get missing: %v", err)
	}
	if err := s.Delete(ctx, memory.NewID()); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("Delete missing: %v", err)
	}
	evs, err := s.Events(ctx, memory.NewID())
	must(t, err)
	if len(evs) != 0 {
		t.Fatalf("events: %v", evs)
	}
}

func testListFilters(t *testing.T, s memory.Store) {
	ctx := context.Background()
	alice := memory.Scope{UserID: uniq("alice"), AgentID: "bot"}
	bob := memory.Scope{UserID: uniq("bob"), AgentID: "bot"}
	a1 := item(alice, "Alice one", nil, base)
	a1.Categories = []string{"work"}
	a1.Metadata = map[string]any{"k": "v"}
	a2 := item(alice, "Alice two", nil, base.Add(time.Minute))
	a2.Categories = []string{"food"}
	a3 := item(memory.Scope{UserID: alice.UserID, AgentID: "other"}, "Alice three", nil, base.Add(2*time.Minute))
	b1 := item(bob, "Bob one", nil, base.Add(3*time.Minute))
	must(t, s.Apply(ctx, []memory.Item{a1, a2, a3, b1}, nil))

	check := func(name string, f memory.Filter, want ...string) {
		t.Helper()
		got, err := s.List(ctx, f)
		must(t, err)
		if !eq(ids(got), want) {
			t.Errorf("%s: got %v want %v", name, ids(got), want)
		}
	}
	check("user scope, newest first", memory.Filter{Scope: memory.Scope{UserID: alice.UserID}}, a3.ID, a2.ID, a1.ID)
	check("user+agent scope", memory.Filter{Scope: alice}, a2.ID, a1.ID)
	check("bob isolated", memory.Filter{Scope: bob}, b1.ID)
	check("category", memory.Filter{Scope: alice, Categories: []string{"food", "nope"}}, a2.ID)
	check("metadata", memory.Filter{Scope: alice, Metadata: map[string]any{"k": "v"}}, a1.ID)
	check("metadata miss", memory.Filter{Scope: alice, Metadata: map[string]any{"k": "x"}})
	check("hash", memory.Filter{Scope: alice, Hash: memory.TextHash("alice  TWO")}, a2.ID)
	check("limit", memory.Filter{Scope: memory.Scope{UserID: alice.UserID}, Limit: 2}, a3.ID, a2.ID)
	check("offset", memory.Filter{Scope: memory.Scope{UserID: alice.UserID}, Limit: 2, Offset: 2}, a1.ID)
	check("offset past end", memory.Filter{Scope: memory.Scope{UserID: alice.UserID}, Offset: 10})
}

func testTemporal(t *testing.T, s memory.Store) {
	ctx := context.Background()
	scope := memory.Scope{UserID: uniq("t")}
	old := item(scope, "Lives in Paris", nil, base)
	end := base.Add(24 * time.Hour)
	old.ValidTo = &end
	cur := item(scope, "Lives in Lisbon", nil, end)
	must(t, s.Apply(ctx, []memory.Item{old, cur}, nil))

	list := func(f memory.Filter) []string {
		got, err := s.List(ctx, f)
		must(t, err)
		return ids(got)
	}
	if got := list(memory.Filter{Scope: scope}); !eq(got, []string{cur.ID}) {
		t.Errorf("current only: %v", got)
	}
	if got := list(memory.Filter{Scope: scope, IncludeInvalid: true}); !eq(got, []string{cur.ID, old.ID}) {
		t.Errorf("include invalid: %v", got)
	}
	at := base.Add(time.Hour)
	if got := list(memory.Filter{Scope: scope, AsOf: &at}); !eq(got, []string{old.ID}) {
		t.Errorf("as_of before change: %v", got)
	}
	if got := list(memory.Filter{Scope: scope, AsOf: &end}); !eq(got, []string{cur.ID}) {
		t.Errorf("as_of at change: %v", got)
	}
	before := base.Add(-time.Hour)
	if got := list(memory.Filter{Scope: scope, AsOf: &before}); len(got) != 0 {
		t.Errorf("as_of before everything: %v", got)
	}
}

func testSearchVector(t *testing.T, s memory.Store) {
	ctx := context.Background()
	scope := memory.Scope{UserID: uniq("v")}
	x := item(scope, "x", []float32{1, 0, 0}, base)
	xy := item(scope, "xy", []float32{1, 1, 0}, base)
	z := item(scope, "z", []float32{0, 0, 1}, base)
	none := item(scope, "no embedding", nil, base)
	end := base.Add(time.Hour)
	gone := item(scope, "gone", []float32{1, 0, 0.01}, base)
	gone.ValidTo = &end
	other := item(memory.Scope{UserID: uniq("v")}, "other user", []float32{1, 0, 0}, base)
	must(t, s.Apply(ctx, []memory.Item{x, xy, z, none, gone, other}, nil))

	got, err := s.SearchVector(ctx, []float32{1, 0, 0}, memory.Filter{Scope: scope}, 10)
	must(t, err)
	if !eq(scoredIDs(got), []string{x.ID, xy.ID, z.ID}) {
		t.Fatalf("vector order: %v", scoredIDs(got))
	}
	if got[0].Score < 0.99 || got[1].Score < 0.7 || got[1].Score > 0.72 || got[2].Score > 0.01 {
		t.Fatalf("cosine scores: %v %v %v", got[0].Score, got[1].Score, got[2].Score)
	}
	if len(got[0].Item.Embedding) != 3 {
		t.Fatalf("search results must carry embeddings")
	}
	got, err = s.SearchVector(ctx, []float32{1, 0, 0}, memory.Filter{Scope: scope}, 1)
	must(t, err)
	if len(got) != 1 {
		t.Fatalf("k=1: %d", len(got))
	}
	got, err = s.SearchVector(ctx, []float32{1, 0, 0}, memory.Filter{Scope: scope, IncludeInvalid: true}, 10)
	must(t, err)
	if len(got) != 4 {
		t.Fatalf("include invalid: %v", scoredIDs(got))
	}
}

func testSearchKeyword(t *testing.T, s memory.Store) {
	ctx := context.Background()
	scope := memory.Scope{UserID: uniq("k")}
	a := item(scope, "Allergic to peanuts and shellfish", nil, base)
	b := item(scope, "Enjoys hiking in the mountains", nil, base)
	c := item(scope, "Peanuts peanuts peanuts are a snack he avoids", nil, base)
	d := item(scope, "Works as a nurse", nil, base)
	other := item(memory.Scope{UserID: uniq("k")}, "Allergic to peanuts", nil, base)
	must(t, s.Apply(ctx, []memory.Item{a, b, c, d, other}, nil))

	got, err := s.SearchKeyword(ctx, "peanut allergy?", memory.Filter{Scope: scope}, 10)
	must(t, err)
	gotIDs := scoredIDs(got)
	if len(gotIDs) < 2 || !(contains(gotIDs[:2], a.ID) && contains(gotIDs[:2], c.ID)) {
		t.Fatalf("keyword results %v, want %s and %s first", gotIDs, a.ID, c.ID)
	}
	for _, id := range gotIDs {
		if id == b.ID || id == d.ID || id == other.ID {
			t.Fatalf("unexpected keyword match %s in %v", id, gotIDs)
		}
	}
	for i := 1; i < len(got); i++ {
		if got[i].Score > got[i-1].Score {
			t.Fatalf("not sorted by score")
		}
	}
	got, err = s.SearchKeyword(ctx, "hiking", memory.Filter{Scope: scope}, 10)
	must(t, err)
	if !eq(scoredIDs(got), []string{b.ID}) || got[0].Score <= 0 {
		t.Fatalf("hiking: %v", scoredIDs(got))
	}
	got, err = s.SearchKeyword(ctx, "zebra", memory.Filter{Scope: scope}, 10)
	must(t, err)
	if len(got) != 0 {
		t.Fatalf("zebra: %v", scoredIDs(got))
	}
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func testEventsAndDelete(t *testing.T, s memory.Store) {
	ctx := context.Background()
	scope := memory.Scope{UserID: uniq("e")}
	live := item(scope, "v2", nil, base.Add(time.Hour))
	live.Version = 2
	arch := item(scope, "v1", nil, base)
	end := base.Add(time.Hour)
	arch.ValidTo = &end
	arch.VersionOf = live.ID
	arch.SupersededBy = live.ID
	keep := item(scope, "unrelated", nil, base)
	evs := []memory.Event{
		{ID: memory.NewID(), MemoryID: live.ID, Type: memory.EventUpdate, OldText: "v1", NewText: "v2", RelatedID: arch.ID, CreatedAt: base.Add(time.Hour)},
		{ID: memory.NewID(), MemoryID: live.ID, Type: memory.EventAdd, NewText: "v1", CreatedAt: base},
		{ID: memory.NewID(), MemoryID: keep.ID, Type: memory.EventAdd, NewText: "unrelated", CreatedAt: base},
	}
	must(t, s.Apply(ctx, []memory.Item{live, arch, keep}, evs))

	got, err := s.Events(ctx, live.ID)
	must(t, err)
	if len(got) != 2 || got[0].Type != memory.EventAdd || got[1].Type != memory.EventUpdate ||
		got[1].OldText != "v1" || got[1].NewText != "v2" || got[1].RelatedID != arch.ID || !got[1].CreatedAt.Equal(base.Add(time.Hour)) {
		t.Fatalf("events: %+v", got)
	}

	must(t, s.Delete(ctx, live.ID))
	if _, err := s.Get(ctx, live.ID); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("live not deleted: %v", err)
	}
	if _, err := s.Get(ctx, arch.ID); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("archived version not deleted: %v", err)
	}
	if got, _ := s.Events(ctx, live.ID); len(got) != 0 {
		t.Fatalf("events not deleted: %v", got)
	}
	if _, err := s.Get(ctx, keep.ID); err != nil {
		t.Fatalf("unrelated item deleted: %v", err)
	}
	if got, _ := s.Events(ctx, keep.ID); len(got) != 1 {
		t.Fatalf("unrelated events deleted: %v", got)
	}
}

func testDeleteScope(t *testing.T, s memory.Store) {
	ctx := context.Background()
	u := uniq("d")
	a := item(memory.Scope{UserID: u, AgentID: "a"}, "one", nil, base)
	b := item(memory.Scope{UserID: u, AgentID: "b"}, "two", nil, base)
	end := base.Add(time.Hour)
	b2 := item(memory.Scope{UserID: u, AgentID: "b"}, "old two", nil, base)
	b2.ValidTo = &end
	c := item(memory.Scope{UserID: uniq("d"), AgentID: "a"}, "three", nil, base)
	ev := memory.Event{ID: memory.NewID(), MemoryID: b.ID, Type: memory.EventAdd, NewText: "two", CreatedAt: base}
	must(t, s.Apply(ctx, []memory.Item{a, b, b2, c}, []memory.Event{ev}))

	n, err := s.DeleteScope(ctx, memory.Scope{UserID: u, AgentID: "b"})
	must(t, err)
	if n != 2 {
		t.Fatalf("deleted %d, want 2 (current and invalidated)", n)
	}
	if got, _ := s.Events(ctx, b.ID); len(got) != 0 {
		t.Fatalf("events kept: %v", got)
	}
	if _, err := s.Get(ctx, a.ID); err != nil {
		t.Fatalf("other agent deleted: %v", err)
	}
	n, err = s.DeleteScope(ctx, memory.Scope{UserID: u})
	must(t, err)
	if n != 1 {
		t.Fatalf("deleted %d, want 1", n)
	}
	if _, err := s.Get(ctx, c.ID); err != nil {
		t.Fatalf("other user deleted: %v", err)
	}
}

func testConcurrent(t *testing.T, s memory.Store) {
	ctx := context.Background()
	scope := memory.Scope{UserID: uniq("c")}
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			it := item(scope, fmt.Sprintf("fact number %d", i), []float32{float32(i), 1, 0}, base)
			errs <- s.Apply(ctx, []memory.Item{it}, []memory.Event{{ID: memory.NewID(), MemoryID: it.ID, Type: memory.EventAdd, CreatedAt: base}})
		}(i)
		go func() {
			defer wg.Done()
			_, err := s.SearchKeyword(ctx, "fact", memory.Filter{Scope: scope}, 5)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		must(t, err)
	}
	got, err := s.List(ctx, memory.Filter{Scope: scope})
	must(t, err)
	if len(got) != 20 {
		t.Fatalf("got %d items, want 20", len(got))
	}
}
