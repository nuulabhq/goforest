// Package cache provides Forest's pluggable caching layer (NestJS CacheModule +
// Keyv equivalent): bounded LRU in-memory store, Redis store, L1+L2 tiered cache,
// singleflight stampede protection, cache tags/invalidation, hit/miss stats,
// generic Remember[T], and HTTP CacheInterceptor.
package cache

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nuulabhq/goforest"
)

// Store is Forest's unified cache interface.
type Store interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
	Clear(ctx context.Context) error
}

// PrefixClearer is an optional Store capability for removing all keys with
// a literal prefix. An empty prefix selects every key in the store.
type PrefixClearer interface {
	ClearPrefix(ctx context.Context, prefix string) error
}

// ErrPrefixClearUnsupported means a store cannot clear a namespace safely.
var ErrPrefixClearUnsupported = errors.New("cache: store does not support clearing a key prefix")

func clearPrefix(ctx context.Context, store Store, prefix string) error {
	if c, ok := store.(PrefixClearer); ok {
		return c.ClearPrefix(ctx, prefix)
	}
	return ErrPrefixClearUnsupported
}

// Tagger is an optional Store capability for tag-based group invalidation.
type Tagger interface {
	SetWithTags(ctx context.Context, key string, value []byte, ttl time.Duration, tags ...string) error
	InvalidateTag(ctx context.Context, tag string) error
}

// Stats reports cache hit/miss/eviction telemetry.
type Stats struct {
	Hits      int64   `json:"hits"`
	Misses    int64   `json:"misses"`
	Evictions int64   `json:"evictions"`
	Entries   int     `json:"entries"`
	HitRatio  float64 `json:"hit_ratio"`
}

// A miss is shared only within one store instance and result type. In
// particular, different tenant wrappers may use the same logical key.
type flightKey struct {
	store  Store
	key    string
	result reflect.Type
}
type flightCall struct {
	done chan struct{}
	val  []byte
	err  error
}

var (
	flightMu       sync.Mutex
	flights        = make(map[flightKey]*flightCall)
	errLoadAborted = errors.New("cache: loader aborted")
)

// Remember returns the cached value or loads and stores it with the given TTL.
// Concurrent misses on the same store pointer, key and result type share a
// loader. A caller waiting for that loader may cancel its own context.
func Remember[T any](ctx context.Context, store Store, key string, ttl time.Duration, loader func(context.Context) (T, error)) (T, error) {
	var zero T
	if store != nil {
		if raw, ok, err := store.Get(ctx, key); err == nil && ok {
			var out T
			if json.Unmarshal(raw, &out) == nil {
				return out, nil
			}
		}
	}
	// Value-based stores may be non-comparable and have no stable identity.
	// A nil store must not link otherwise unrelated callers.
	var call *flightCall
	if store != nil && reflect.TypeOf(store).Kind() == reflect.Pointer {
		id := flightKey{store, key, reflect.TypeFor[T]()}
		flightMu.Lock()
		if running := flights[id]; running != nil {
			flightMu.Unlock()
			select {
			case <-ctx.Done():
				return zero, ctx.Err()
			case <-running.done:
				if running.err != nil {
					return zero, running.err
				}
				var out T
				if err := json.Unmarshal(running.val, &out); err != nil {
					return zero, err
				}
				return out, nil
			}
		}
		call = &flightCall{done: make(chan struct{}), err: errLoadAborted}
		flights[id] = call
		flightMu.Unlock()
		// Always release waiters, including on a loader or store panic.
		defer func() {
			flightMu.Lock()
			delete(flights, id)
			close(call.done)
			flightMu.Unlock()
		}()
	}
	val, err := loader(ctx)
	if err != nil {
		if call != nil {
			call.err = err
		}
		return zero, err
	}
	data, err := json.Marshal(val)
	if err == nil && store != nil {
		_ = store.Set(ctx, key, data, ttl)
	}
	if call != nil {
		call.val, call.err = data, err
	}
	return val, err
}

// RememberWithTags is like Remember but tags the cached entry for group invalidation.
func RememberWithTags[T any](ctx context.Context, store Store, key string, ttl time.Duration, tags []string, loader func(context.Context) (T, error)) (T, error) {
	val, err := Remember(ctx, store, key, ttl, loader)
	if err == nil && len(tags) > 0 {
		if tagger, ok := store.(Tagger); ok {
			if data, mErr := json.Marshal(val); mErr == nil {
				_ = tagger.SetWithTags(ctx, key, data, ttl, tags...)
			}
		}
	}
	return val, err
}

/* ───────────────────────── Bounded LRU MemoryStore ───────────────────────── */

// MemoryConfig configures a bounded LRU MemoryStore.
type MemoryConfig struct {
	// MaxEntries caps the cache size using LRU eviction (default 10,000; <=0 unlimited).
	MaxEntries int
	// DefaultTTL is used whenever Set is called with ttl == 0.
	DefaultTTL time.Duration
}

type lruEntry struct {
	key       string
	data      []byte
	expiresAt time.Time
	tags      []string
}

// MemoryStore is a concurrency-safe, bounded LRU in-memory TTL cache with tag invalidation & stats.
type MemoryStore struct {
	mu         sync.Mutex
	maxEntries int
	defaultTTL time.Duration
	ll         *list.List
	items      map[string]*list.Element
	tagIndex   map[string]map[string]struct{}

	hits      atomic.Int64
	misses    atomic.Int64
	evictions atomic.Int64
}

// NewMemory creates a bounded LRU in-memory TTL cache (defaults to 10,000 max entries).
func NewMemory(cfg ...MemoryConfig) *MemoryStore {
	c := MemoryConfig{MaxEntries: 10_000}
	if len(cfg) > 0 {
		c = cfg[0]
	}
	return &MemoryStore{
		maxEntries: c.MaxEntries,
		defaultTTL: c.DefaultTTL,
		ll:         list.New(),
		items:      make(map[string]*list.Element),
		tagIndex:   make(map[string]map[string]struct{}),
	}
}

func (m *MemoryStore) Get(_ context.Context, key string) ([]byte, bool, error) {
	m.mu.Lock()
	el, ok := m.items[key]
	if !ok {
		m.mu.Unlock()
		m.misses.Add(1)
		return nil, false, nil
	}
	entry := el.Value.(*lruEntry)
	if !entry.expiresAt.IsZero() && time.Now().After(entry.expiresAt) {
		m.removeElementLocked(el)
		m.mu.Unlock()
		m.misses.Add(1)
		return nil, false, nil
	}
	m.ll.MoveToFront(el)
	cp := make([]byte, len(entry.data))
	copy(cp, entry.data)
	m.mu.Unlock()
	m.hits.Add(1)
	return cp, true, nil
}

func (m *MemoryStore) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return m.SetWithTags(ctx, key, value, ttl)
}

func (m *MemoryStore) SetWithTags(_ context.Context, key string, value []byte, ttl time.Duration, tags ...string) error {
	if ttl <= 0 {
		ttl = m.defaultTTL
	}
	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}
	cp := make([]byte, len(value))
	copy(cp, value)

	m.mu.Lock()
	defer m.mu.Unlock()

	if existing, ok := m.items[key]; ok {
		m.removeElementLocked(existing)
	}

	entry := &lruEntry{
		key:       key,
		data:      cp,
		expiresAt: exp,
		tags:      append([]string(nil), tags...),
	}
	el := m.ll.PushFront(entry)
	m.items[key] = el
	for _, tag := range tags {
		if m.tagIndex[tag] == nil {
			m.tagIndex[tag] = make(map[string]struct{})
		}
		m.tagIndex[tag][key] = struct{}{}
	}

	// Enforce bounded LRU capacity
	for m.maxEntries > 0 && m.ll.Len() > m.maxEntries {
		oldest := m.ll.Back()
		if oldest == nil {
			break
		}
		m.removeElementLocked(oldest)
		m.evictions.Add(1)
	}
	return nil
}

func (m *MemoryStore) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	if el, ok := m.items[key]; ok {
		m.removeElementLocked(el)
	}
	m.mu.Unlock()
	return nil
}

func (m *MemoryStore) InvalidateTag(_ context.Context, tag string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	keys := m.tagIndex[tag]
	for k := range keys {
		if el, ok := m.items[k]; ok {
			m.removeElementLocked(el)
		}
	}
	delete(m.tagIndex, tag)
	return nil
}

func (m *MemoryStore) Clear(_ context.Context) error {
	m.mu.Lock()
	m.ll.Init()
	m.items = make(map[string]*list.Element)
	m.tagIndex = make(map[string]map[string]struct{})
	m.mu.Unlock()
	return nil
}

// ClearPrefix removes matching entries and their tag memberships.
func (m *MemoryStore) ClearPrefix(ctx context.Context, prefix string) error {
	if prefix == "" {
		return m.Clear(ctx)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, el := range m.items {
		if strings.HasPrefix(key, prefix) {
			m.removeElementLocked(el)
		}
	}
	return nil
}

// Stats returns cache hit, miss, eviction, and entry metrics.
func (m *MemoryStore) Stats() Stats {
	m.mu.Lock()
	n := len(m.items)
	m.mu.Unlock()
	h := m.hits.Load()
	ms := m.misses.Load()
	var ratio float64
	if total := h + ms; total > 0 {
		ratio = float64(h) / float64(total)
	}
	return Stats{
		Hits:      h,
		Misses:    ms,
		Evictions: m.evictions.Load(),
		Entries:   n,
		HitRatio:  ratio,
	}
}

func (m *MemoryStore) removeElementLocked(el *list.Element) {
	entry := el.Value.(*lruEntry)
	m.ll.Remove(el)
	delete(m.items, entry.key)
	for _, tag := range entry.tags {
		if set, ok := m.tagIndex[tag]; ok {
			delete(set, entry.key)
			if len(set) == 0 {
				delete(m.tagIndex, tag)
			}
		}
	}
}

/* ───────────────────────── Namespace Wrapper ───────────────────────── */

// Namespaced wraps any Store with an automatic key prefix (e.g. "tenant:42:").
type Namespaced struct {
	store  Store
	prefix string
}

// WithNamespace returns a Store whose keys are prefixed with prefix + ":".
func WithNamespace(store Store, prefix string) *Namespaced {
	return &Namespaced{store: store, prefix: prefix + ":"}
}

func (n *Namespaced) Get(ctx context.Context, key string) ([]byte, bool, error) {
	return n.store.Get(ctx, n.prefix+key)
}
func (n *Namespaced) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return n.store.Set(ctx, n.prefix+key, value, ttl)
}
func (n *Namespaced) Delete(ctx context.Context, key string) error {
	return n.store.Delete(ctx, n.prefix+key)
}

// Clear removes only this namespace's keys. It returns ErrPrefixClearUnsupported
// if the backing store cannot clear by prefix.
func (n *Namespaced) Clear(ctx context.Context) error {
	return n.ClearPrefix(ctx, "")
}

// ClearPrefix removes keys with a literal prefix within this namespace.
func (n *Namespaced) ClearPrefix(ctx context.Context, prefix string) error {
	return clearPrefix(ctx, n.store, n.prefix+prefix)
}

/* ───────────────────────── HTTP CacheInterceptor ───────────────────────── */

// InterceptorOptions customizes HTTP response caching (NestJS @CacheKey / @CacheTTL style).
type InterceptorOptions struct {
	Store    Store
	TTL      time.Duration
	KeyFunc  func(ctx *forest.Ctx) string
	SkipFunc func(ctx *forest.Ctx) bool
	Tags     []string
}

// Interceptor returns a NestJS-style HTTP response CacheInterceptor for GET requests.
func Interceptor(store Store, ttl time.Duration) forest.Interceptor {
	return InterceptorWithOptions(InterceptorOptions{Store: store, TTL: ttl})
}

// InterceptorWithOptions returns a configurable HTTP response CacheInterceptor
// supporting custom cache keys, skip predicates, and cache tags.
func InterceptorWithOptions(opt InterceptorOptions) forest.Interceptor {
	if opt.KeyFunc == nil {
		opt.KeyFunc = func(ctx *forest.Ctx) string { return "http:" + ctx.Request().URL.RequestURI() }
	}
	return forest.InterceptorFunc(func(ctx *forest.Ctx, next forest.HandlerFunc) error {
		if ctx.Method() != http.MethodGet || opt.Store == nil {
			return next(ctx)
		}
		if opt.SkipFunc != nil && opt.SkipFunc(ctx) {
			return next(ctx)
		}
		key := opt.KeyFunc(ctx)
		if raw, ok, err := opt.Store.Get(ctx.Context(), key); err == nil && ok {
			var cached cachedResponse
			if json.Unmarshal(raw, &cached) == nil {
				ctx.SetHeader("X-Cache", "HIT")
				return ctx.Bytes(cached.Status, cached.ContentType, cached.Body)
			}
		}

		ctx.SetHeader("X-Cache", "MISS")
		var capRW *captureWriter
		ctx.WrapResponseWriter(func(w http.ResponseWriter) http.ResponseWriter {
			capRW = &captureWriter{ResponseWriter: w, status: http.StatusOK}
			return capRW
		})
		err := next(ctx)
		if err == nil && capRW != nil && capRW.status >= 200 && capRW.status < 300 {
			entry := cachedResponse{
				Status:      capRW.status,
				ContentType: capRW.Header().Get("Content-Type"),
				Body:        capRW.buf.Bytes(),
			}
			if raw, mErr := json.Marshal(entry); mErr == nil {
				if len(opt.Tags) > 0 {
					if tagger, ok := opt.Store.(Tagger); ok {
						_ = tagger.SetWithTags(ctx.Context(), key, raw, opt.TTL, opt.Tags...)
						return nil
					}
				}
				_ = opt.Store.Set(ctx.Context(), key, raw, opt.TTL)
			}
		}
		return err
	})
}

type cachedResponse struct {
	Status      int    `json:"status"`
	ContentType string `json:"content_type"`
	Body        []byte `json:"body"`
}

type captureWriter struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (cw *captureWriter) WriteHeader(code int) {
	cw.status = code
	cw.ResponseWriter.WriteHeader(code)
}

func (cw *captureWriter) Write(b []byte) (int, error) {
	cw.buf.Write(b)
	return cw.ResponseWriter.Write(b)
}

// Module registers a global cache.Store in Forest's DI container (defaults to NewMemory).
func Module(store Store) *forest.Module {
	if store == nil {
		store = NewMemory()
	}
	return forest.NewModule("cache").
		Global().
		Providers(forest.Value[Store](store))
}
