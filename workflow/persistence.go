package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

// ErrPersistence wraps every error caused by saving or loading run state.
// ExecuteWithState returns an error wrapping it when the final save fails.
var ErrPersistence = errors.New("workflow: persistence failed")

// ErrStateNotFound is returned by a StateStore when no state exists for an id.
var ErrStateNotFound = errors.New("workflow: state not found")

// StateStore is the storage backend used by Persistence. Load must return an
// error wrapping ErrStateNotFound when the id does not exist.
type StateStore interface {
	Save(ctx context.Context, id string, data []byte) error
	Load(ctx context.Context, id string) ([]byte, error)
	Delete(ctx context.Context, id string) error
}

// Persistence handles durable workflow storage. Snapshots are JSON-encoded.
type Persistence struct {
	store StateStore
}

// DefaultPersistenceTTL is how long the Redis store keeps a run snapshot.
const DefaultPersistenceTTL = 7 * 24 * time.Hour

// NewPersistence creates persistence backed by Redis, storing snapshots under
// "forest:workflow:<runID>" with a 7-day TTL.
func NewPersistence(client *redis.Client) *Persistence {
	return &Persistence{store: &redisStore{client: client, prefix: "forest:workflow", ttl: DefaultPersistenceTTL}}
}

// NewPersistenceWithStore creates persistence on a custom StateStore.
func NewPersistenceWithStore(store StateStore) *Persistence {
	return &Persistence{store: store}
}

// NewMemoryPersistence creates in-process persistence (useful for tests and
// single-process deployments; nothing survives a restart).
func NewMemoryPersistence() *Persistence {
	return &Persistence{store: NewMemoryStore()}
}

// Save saves workflow state. It returns an error wrapping ErrPersistence when
// the state cannot be encoded or stored.
func (p *Persistence) Save(ctx context.Context, state *State) error {
	snapshot := state.Snapshot()
	data, err := json.Marshal(snapshot)
	if err != nil {
		return fmt.Errorf("%w: encode run %s: %v", ErrPersistence, snapshot.ID, err)
	}
	if err := p.store.Save(ctx, snapshot.ID, data); err != nil {
		return fmt.Errorf("%w: save run %s: %w", ErrPersistence, snapshot.ID, err)
	}
	return nil
}

// Load loads workflow state. Compensation handlers are not restored here; the
// engine rebuilds them from the workflow definition when the run resumes.
func (p *Persistence) Load(ctx context.Context, id string) (*State, error) {
	data, err := p.store.Load(ctx, id)
	if err != nil {
		return nil, err
	}
	var snap StateSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, fmt.Errorf("%w: decode run %s: %v", ErrPersistence, id, err)
	}
	return stateFromSnapshot(&snap), nil
}

// Exists reports whether a snapshot exists for id.
func (p *Persistence) Exists(ctx context.Context, id string) (bool, error) {
	if es, ok := p.store.(interface {
		Exists(ctx context.Context, id string) (bool, error)
	}); ok {
		return es.Exists(ctx, id)
	}
	_, err := p.store.Load(ctx, id)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, ErrStateNotFound) {
		return false, nil
	}
	return false, err
}

// Delete removes workflow state.
func (p *Persistence) Delete(ctx context.Context, id string) error {
	return p.store.Delete(ctx, id)
}

// ============ Redis store ============

type redisStore struct {
	client *redis.Client
	prefix string
	ttl    time.Duration
}

func (r *redisStore) key(id string) string { return fmt.Sprintf("%s:%s", r.prefix, id) }

func (r *redisStore) Save(ctx context.Context, id string, data []byte) error {
	return r.client.Set(ctx, r.key(id), data, r.ttl).Err()
}

func (r *redisStore) Load(ctx context.Context, id string) ([]byte, error) {
	data, err := r.client.Get(ctx, r.key(id)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, fmt.Errorf("%w: %s", ErrStateNotFound, id)
	}
	return data, err
}

func (r *redisStore) Exists(ctx context.Context, id string) (bool, error) {
	n, err := r.client.Exists(ctx, r.key(id)).Result()
	return n > 0, err
}

func (r *redisStore) Delete(ctx context.Context, id string) error {
	return r.client.Del(ctx, r.key(id)).Err()
}

// ============ Memory store ============

// MemoryStore is an in-process StateStore.
type MemoryStore struct {
	mu   sync.RWMutex
	data map[string][]byte
}

// NewMemoryStore creates an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{data: make(map[string][]byte)}
}

// Save stores a copy of data.
func (m *MemoryStore) Save(_ context.Context, id string, data []byte) error {
	m.mu.Lock()
	m.data[id] = append([]byte(nil), data...)
	m.mu.Unlock()
	return nil
}

// Load returns the stored data or ErrStateNotFound.
func (m *MemoryStore) Load(_ context.Context, id string) ([]byte, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	d, ok := m.data[id]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrStateNotFound, id)
	}
	return append([]byte(nil), d...), nil
}

// Delete removes the stored data.
func (m *MemoryStore) Delete(_ context.Context, id string) error {
	m.mu.Lock()
	delete(m.data, id)
	m.mu.Unlock()
	return nil
}
