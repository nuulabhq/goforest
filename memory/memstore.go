package memory

import (
	"context"
	"sort"
	"sync"
)

// InMemoryStore keeps everything in process memory and searches by brute
// force. It is the default Store; use it for tests, demos and small
// single-process deployments.
type InMemoryStore struct {
	mu sync.RWMutex
	st state
	// persist, when set, is called with the write lock held after every
	// successful mutation (used by FileStore). Its error rolls the change back.
	persist func(*state) error
}

// NewInMemoryStore returns an empty in-memory store.
func NewInMemoryStore() *InMemoryStore {
	return &InMemoryStore{st: newState()}
}

// state is the full content of a brute-force store.
type state struct {
	Items  map[string]Item    `json:"items"`
	Events map[string][]Event `json:"events"` // by memory ID
}

func newState() state {
	return state{Items: map[string]Item{}, Events: map[string][]Event{}}
}

func (s *state) clone() state {
	out := state{Items: make(map[string]Item, len(s.Items)), Events: make(map[string][]Event, len(s.Events))}
	for k, v := range s.Items {
		out.Items[k] = v
	}
	for k, v := range s.Events {
		out.Events[k] = append([]Event(nil), v...)
	}
	return out
}

// mutate runs fn on the state; when a persist hook is set the state is
// snapshotted first and restored if fn or persist fails.
func (m *InMemoryStore) mutate(fn func(*state) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	var backup state
	if m.persist != nil {
		backup = m.st.clone()
	}
	if err := fn(&m.st); err != nil {
		if m.persist != nil {
			m.st = backup
		}
		return err
	}
	if m.persist != nil {
		if err := m.persist(&m.st); err != nil {
			m.st = backup
			return err
		}
	}
	return nil
}

// Apply implements Store.
func (m *InMemoryStore) Apply(ctx context.Context, items []Item, events []Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.mutate(func(s *state) error {
		for _, it := range items {
			s.Items[it.ID] = it.Clone()
		}
		for _, ev := range events {
			s.Events[ev.MemoryID] = append(s.Events[ev.MemoryID], ev)
		}
		return nil
	})
}

// Get implements Store.
func (m *InMemoryStore) Get(ctx context.Context, id string) (*Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	it, ok := m.st.Items[id]
	if !ok {
		return nil, ErrNotFound
	}
	c := it.Clone()
	return &c, nil
}

// Delete implements Store.
func (m *InMemoryStore) Delete(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.mutate(func(s *state) error {
		if _, ok := s.Items[id]; !ok {
			return ErrNotFound
		}
		for k, it := range s.Items {
			if k == id || it.VersionOf == id {
				delete(s.Items, k)
				delete(s.Events, k)
			}
		}
		return nil
	})
}

// List implements Store.
func (m *InMemoryStore) List(ctx context.Context, f Filter) ([]Item, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	out := make([]Item, 0)
	for _, it := range m.st.Items {
		if f.Match(&it) {
			out = append(out, it.Clone())
		}
	}
	m.mu.RUnlock()
	SortByUpdated(out)
	return f.Page(out), nil
}

// SearchVector implements Store.
func (m *InMemoryStore) SearchVector(ctx context.Context, vec []float32, f Filter, k int) ([]Scored, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	out := make([]Scored, 0)
	for _, it := range m.st.Items {
		if len(it.Embedding) == 0 || !f.Match(&it) {
			continue
		}
		out = append(out, Scored{Item: it.Clone(), Score: Cosine(vec, it.Embedding)})
	}
	m.mu.RUnlock()
	return TopK(out, k), nil
}

// SearchKeyword implements Store.
func (m *InMemoryStore) SearchKeyword(ctx context.Context, query string, f Filter, k int) ([]Scored, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	cands := make([]Item, 0)
	for _, it := range m.st.Items {
		if f.Match(&it) {
			cands = append(cands, it.Clone())
		}
	}
	m.mu.RUnlock()
	docs := make([]string, len(cands))
	for i, it := range cands {
		docs[i] = it.Text
	}
	scores := BM25(query, docs)
	out := make([]Scored, 0)
	for i, sc := range scores {
		if sc > 0 {
			out = append(out, Scored{Item: cands[i], Score: sc})
		}
	}
	return TopK(out, k), nil
}

// Events implements Store.
func (m *InMemoryStore) Events(ctx context.Context, memoryID string) ([]Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	out := append([]Event{}, m.st.Events[memoryID]...)
	m.mu.RUnlock()
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

// DeleteScope implements Store.
func (m *InMemoryStore) DeleteScope(ctx context.Context, scope Scope) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if scope.IsZero() {
		return 0, errScopeRequired("DeleteScope")
	}
	n := 0
	err := m.mutate(func(s *state) error {
		for k, it := range s.Items {
			if scope.Contains(it.Scope) {
				delete(s.Items, k)
				delete(s.Events, k)
				n++
			}
		}
		return nil
	})
	return n, err
}

// Close implements Store.
func (m *InMemoryStore) Close() error { return nil }
