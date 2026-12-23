package memory

import (
	"context"
	"encoding/json"
	"sort"
	"time"
)

// Store persists memory items and their history for the native engine.
// Implementations must be safe for concurrent use. Run the conformance suite
// in package storetest against any new implementation.
type Store interface {
	// Apply upserts items (by ID) and appends events in one atomic step.
	Apply(ctx context.Context, items []Item, events []Event) error
	// Get returns an item by ID, or ErrNotFound.
	Get(ctx context.Context, id string) (*Item, error)
	// Delete removes the item with this ID, every item whose VersionOf is
	// this ID, and the events of all of them. It returns ErrNotFound when no
	// item has this ID.
	Delete(ctx context.Context, id string) error
	// List returns the items matching f, most recently updated first.
	List(ctx context.Context, f Filter) ([]Item, error)
	// SearchVector returns up to k items matching f, ordered by cosine
	// similarity to vec (Score). Items without an embedding are skipped.
	SearchVector(ctx context.Context, vec []float32, f Filter, k int) ([]Scored, error)
	// SearchKeyword returns up to k items matching f that share terms with
	// query, ordered by a BM25-style score (higher is better).
	SearchKeyword(ctx context.Context, query string, f Filter, k int) ([]Scored, error)
	// Events returns the events of a memory, oldest first.
	Events(ctx context.Context, memoryID string) ([]Event, error)
	// DeleteScope removes every item inside scope (see Scope.Contains) and
	// their events, and returns how many items were removed. The scope is
	// never empty.
	DeleteScope(ctx context.Context, scope Scope) (int, error)
	// Close releases resources.
	Close() error
}

// Scored is an item with a store-level relevance score.
type Scored struct {
	Item  Item
	Score float64
}

// Filter selects items in a Store.
type Filter struct {
	Scope Scope
	// Metadata requires exact matches on these top-level keys.
	Metadata map[string]any
	// Categories keeps items having at least one of them.
	Categories []string
	// Hash keeps items with this TextHash.
	Hash string
	// AsOf keeps the items valid at that time. When nil and IncludeInvalid
	// is false, only current items match.
	AsOf           *time.Time
	IncludeInvalid bool
	// Limit (0 = no limit) and Offset apply to List only.
	Limit  int
	Offset int
}

// Match reports whether it passes the filter. Stores without a query
// language use it directly; others must implement the same semantics.
func (f Filter) Match(it *Item) bool {
	if !f.Scope.Contains(it.Scope) {
		return false
	}
	switch {
	case f.AsOf != nil:
		if !it.ValidAt(*f.AsOf) {
			return false
		}
	case !f.IncludeInvalid:
		if !it.Current() {
			return false
		}
	}
	if f.Hash != "" && it.Hash != f.Hash {
		return false
	}
	if len(f.Categories) > 0 && !anyIn(f.Categories, it.Categories) {
		return false
	}
	for k, want := range f.Metadata {
		got, ok := it.Metadata[k]
		if !ok || !jsonEqual(got, want) {
			return false
		}
	}
	return true
}

func anyIn(want, have []string) bool {
	for _, w := range want {
		for _, h := range have {
			if w == h {
				return true
			}
		}
	}
	return false
}

// jsonEqual compares two values by their JSON encoding, so 1 and 1.0 (as
// decoded from JSON) are equal.
func jsonEqual(a, b any) bool {
	ab, err1 := json.Marshal(a)
	bb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(ab) == string(bb)
}

// SortByUpdated orders items most recently updated first (ties by ID).
func SortByUpdated(items []Item) {
	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].UpdatedAt.Equal(items[j].UpdatedAt) {
			return items[i].UpdatedAt.After(items[j].UpdatedAt)
		}
		return items[i].ID < items[j].ID
	})
}

// Page applies f.Offset and f.Limit to a sorted slice.
func (f Filter) Page(items []Item) []Item {
	if f.Offset > 0 {
		if f.Offset >= len(items) {
			return []Item{}
		}
		items = items[f.Offset:]
	}
	if f.Limit > 0 && len(items) > f.Limit {
		items = items[:f.Limit]
	}
	return items
}
