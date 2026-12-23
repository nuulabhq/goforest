// Package flags provides scoped feature flags with percentage rollouts, per-subject
// overrides, dynamic resolvers, and route guards (Laravel Pennant equivalent).
package flags

import (
	"context"
	"encoding/json"
	"hash/fnv"
	"slices"
	"sync"

	"github.com/redis/go-redis/v9"

	"github.com/nuulabhq/goforest"
)

// Subject identifies the actor/tenant/scope being evaluated against a feature flag.
type Subject struct {
	Key        string         `json:"key"`
	Attributes map[string]any `json:"attributes,omitempty"`
}

// Rule defines how a feature flag evaluates for a given Subject.
type Rule struct {
	Key        string                                               `json:"key"`
	Enabled    bool                                                 `json:"enabled"`
	RolloutPct int                                                  `json:"rollout_pct,omitempty"` // 0..100 deterministic percentage rollout
	AllowKeys  []string                                             `json:"allow_keys,omitempty"`
	DenyKeys   []string                                             `json:"deny_keys,omitempty"`
	Resolver   func(ctx context.Context, subj Subject) (bool, error) `json:"-"`
}

// Store persists feature flag rules across instances.
type Store interface {
	Get(ctx context.Context, key string) (*Rule, bool, error)
	Set(ctx context.Context, rule Rule) error
	Delete(ctx context.Context, key string) error
	List(ctx context.Context) ([]Rule, error)
}

/* ───────────────────────── MemoryStore ───────────────────────── */

type MemoryStore struct {
	mu    sync.RWMutex
	rules map[string]Rule
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{rules: make(map[string]Rule)}
}

func (m *MemoryStore) Get(_ context.Context, key string) (*Rule, bool, error) {
	m.mu.RLock()
	r, ok := m.rules[key]
	m.mu.RUnlock()
	if !ok {
		return nil, false, nil
	}
	cp := r
	return &cp, true, nil
}

func (m *MemoryStore) Set(_ context.Context, rule Rule) error {
	m.mu.Lock()
	m.rules[rule.Key] = rule
	m.mu.Unlock()
	return nil
}

func (m *MemoryStore) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	delete(m.rules, key)
	m.mu.Unlock()
	return nil
}

func (m *MemoryStore) List(_ context.Context) ([]Rule, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Rule, 0, len(m.rules))
	for _, r := range m.rules {
		out = append(out, r)
	}
	return out, nil
}

/* ───────────────────────── RedisStore ───────────────────────── */

// RedisStore persists serializable feature flag rules in Redis/Dragonfly.
type RedisStore struct {
	client *redis.Client
	hash   string
}

func NewRedisStore(client *redis.Client, key ...string) *RedisStore {
	k := "forest:flags"
	if len(key) > 0 && key[0] != "" {
		k = key[0]
	}
	return &RedisStore{client: client, hash: k}
}

func (r *RedisStore) Get(ctx context.Context, key string) (*Rule, bool, error) {
	raw, err := r.client.HGet(ctx, r.hash, key).Bytes()
	if err == redis.Nil {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var rule Rule
	if err := json.Unmarshal(raw, &rule); err != nil {
		return nil, false, err
	}
	return &rule, true, nil
}

func (r *RedisStore) Set(ctx context.Context, rule Rule) error {
	raw, err := json.Marshal(rule)
	if err != nil {
		return err
	}
	return r.client.HSet(ctx, r.hash, rule.Key, raw).Err()
}

func (r *RedisStore) Delete(ctx context.Context, key string) error {
	return r.client.HDel(ctx, r.hash, key).Err()
}

func (r *RedisStore) List(ctx context.Context) ([]Rule, error) {
	all, err := r.client.HGetAll(ctx, r.hash).Result()
	if err != nil {
		return nil, err
	}
	out := make([]Rule, 0, len(all))
	for _, v := range all {
		var rule Rule
		if json.Unmarshal([]byte(v), &rule) == nil {
			out = append(out, rule)
		}
	}
	return out, nil
}

/* ───────────────────────── Manager & Route Guard ───────────────────────── */

// Manager evaluates feature flags with deterministic rollouts, overrides, and dynamic resolvers.
type Manager struct {
	store     Store
	mu        sync.RWMutex
	resolvers map[string]func(ctx context.Context, subj Subject) (bool, error)
}

// NewManager creates a feature flags Manager (defaults to MemoryStore).
func NewManager(store Store) *Manager {
	if store == nil {
		store = NewMemoryStore()
	}
	return &Manager{
		store:     store,
		resolvers: make(map[string]func(context.Context, Subject) (bool, error)),
	}
}

// Define registers or updates a feature flag rule (storing its dynamic Resolver in memory if set).
func (m *Manager) Define(ctx context.Context, rule Rule) error {
	if rule.Resolver != nil {
		m.mu.Lock()
		m.resolvers[rule.Key] = rule.Resolver
		m.mu.Unlock()
	}
	return m.store.Set(ctx, rule)
}

// SetEnabled toggles a flag's global Enabled boolean.
func (m *Manager) SetEnabled(ctx context.Context, key string, enabled bool) error {
	rule, ok, err := m.store.Get(ctx, key)
	if err != nil {
		return err
	}
	if !ok {
		rule = &Rule{Key: key}
	}
	rule.Enabled = enabled
	return m.store.Set(ctx, *rule)
}

// Active evaluates whether feature flag key is enabled for the optional Subject.
// Evaluation precedence: DenyKeys -> AllowKeys -> custom Resolver -> RolloutPct -> Enabled.
func (m *Manager) Active(ctx context.Context, key string, subj ...Subject) bool {
	rule, ok, err := m.store.Get(ctx, key)
	if err != nil || !ok || rule == nil {
		return false
	}
	var s Subject
	if len(subj) > 0 {
		s = subj[0]
	}

	if s.Key != "" {
		if slices.Contains(rule.DenyKeys, s.Key) {
			return false
		}
		if slices.Contains(rule.AllowKeys, s.Key) {
			return true
		}
	}

	m.mu.RLock()
	resolver := m.resolvers[key]
	m.mu.RUnlock()
	if resolver == nil {
		resolver = rule.Resolver
	}
	if resolver != nil {
		active, err := resolver(ctx, s)
		if err == nil {
			return active
		}
	}

	if rule.RolloutPct > 0 && s.Key != "" {
		if rule.RolloutPct >= 100 {
			return true
		}
		return rolloutBucket(key, s.Key) < rule.RolloutPct
	}

	return rule.Enabled
}

// All evaluates every defined feature flag for the optional Subject.
func (m *Manager) All(ctx context.Context, subj ...Subject) map[string]bool {
	rules, err := m.store.List(ctx)
	if err != nil {
		return map[string]bool{}
	}
	out := make(map[string]bool, len(rules))
	for _, r := range rules {
		out[r.Key] = m.Active(ctx, r.Key, subj...)
	}
	return out
}

func rolloutBucket(flagKey, subjectKey string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(flagKey))
	_, _ = h.Write([]byte{':'})
	_, _ = h.Write([]byte(subjectKey))
	return int(h.Sum32() % 100)
}

// Guard creates a DI-backed forest.Guard that returns 404 NotFound when flag key is inactive.
// subjectFn optionally extracts a Subject from ctx (e.g. user ID or tenant ID).
func Guard(key string, subjectFn ...func(ctx *forest.Ctx) Subject) forest.Guard {
	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		mgr, err := forest.Inject[*Manager](ctx)
		if err != nil || mgr == nil {
			return false, forest.NotFound("feature %q not available", key)
		}
		var subj Subject
		if len(subjectFn) > 0 && subjectFn[0] != nil {
			subj = subjectFn[0](ctx)
		}
		if !mgr.Active(ctx.Context(), key, subj) {
			return false, forest.NotFound("feature %q is disabled", key)
		}
		return true, nil
	})
}

// Module creates a global Forest FlagsModule providing *Manager into DI.
func Module(mgr *Manager) *forest.Module {
	if mgr == nil {
		mgr = NewManager(NewMemoryStore())
	}
	return forest.NewModule("flags").
		Global().
		Providers(forest.Value(mgr))
}
