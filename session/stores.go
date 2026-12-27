package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/cache"
)

// Store persists opaque browser session records keyed by a hashed lookup key.
// A plain cache.Store supports one process with strongly consistent reads.
// For multiple instances use FromCASStore with a shared SQL or Redis backend.
// Do not use tiered caches that can serve stale records after revocation.
type Store interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
}

// CASStore is the compare-and-swap session backend contract implemented by
// blueprint/services.SessionStore (NewMemorySessionStore, NewSQLSessionStore,
// and NewRedisSessionStore). Use FromCASStore to reuse those SQL/Redis stores
// for general browser session state.
type CASStore interface {
	Get(ctx context.Context, key string) ([]byte, error)
	CompareAndSwap(ctx context.Context, key string, old, next []byte, ttl time.Duration) (bool, error)
}

// NewMemoryStore creates a bounded LRU in-memory Store backed by cache.MemoryStore.
// Use FromCASStore with a shared Redis or SQL store for multi-instance deployments.
func NewMemoryStore(cfg ...cache.MemoryConfig) Store {
	return cache.NewMemory(cfg...)
}

// FromCacheStore wraps an existing cache.Store with a namespace prefix
// (default "session"). Its read-modify-write lock is process-local. Use
// FromCASStore instead when more than one process can write session state.
func FromCacheStore(store cache.Store, namespace ...string) Store {
	if store == nil {
		store = cache.NewMemory()
	}
	ns := "session"
	if len(namespace) > 0 && strings.TrimSpace(namespace[0]) != "" {
		ns = strings.TrimSpace(namespace[0])
	}
	return cache.WithNamespace(store, ns)
}

// FromCASStore adapts a compare-and-swap store (such as blueprint/services's
// SQLSessionStore, RedisSessionStore, or MemorySessionStore) to session.Store.
// All generated storage keys stay within the 1..128 byte printable-ASCII limit.
func FromCASStore(store CASStore, prefix ...string) Store {
	pfx := "browser:"
	if len(prefix) > 0 && strings.TrimSpace(prefix[0]) != "" {
		pfx = strings.TrimSpace(prefix[0])
		if !strings.HasSuffix(pfx, ":") {
			pfx += ":"
		}
	}
	return &casStoreAdapter{store: store, prefix: pfx}
}

type casStoreAdapter struct {
	store  CASStore
	prefix string
}

const casMaxAttempts = 16

func (a *casStoreAdapter) storageKey(key string) string {
	full := a.prefix + key
	if len(full) >= 1 && len(full) <= 128 && isPrintableASCII(full) {
		return full
	}
	sum := sha256.Sum256([]byte(a.prefix + "\x00" + key))
	return "bs:" + hex.EncodeToString(sum[:])
}

func isPrintableASCII(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func (a *casStoreAdapter) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if a.store == nil {
		return nil, false, errors.New("session: CAS store is nil")
	}
	raw, err := a.store.Get(ctx, a.storageKey(key))
	if err != nil {
		return nil, false, err
	}
	if raw == nil {
		return nil, false, nil
	}
	return raw, true, nil
}

// A blind Set can only create a new ID. Edits use the exact record read by
// the request as their comparison value, never a refreshed copy.
func (a *casStoreAdapter) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return a.swap(ctx, key, nil, value, ttl)
}

func (a *casStoreAdapter) swap(ctx context.Context, key string, old, next []byte, ttl time.Duration) error {
	if a.store == nil {
		return errors.New("session: CAS store is nil")
	}
	ok, err := a.store.CompareAndSwap(ctx, a.storageKey(key), old, next, ttl)
	if err == nil && !ok {
		return ErrConflict
	}
	return err
}

// For plain stores, serialize each compare-and-write together with revocation.
// Share these locks between managers and namespaces in the process. The key
// ends in a uniformly distributed hex digest, so an ID holds only one stripe.
var cacheLocks [256]sync.Mutex

func cacheLock(key string) *sync.Mutex {
	var stripe [1]byte
	// Every internal key is "sid:" plus a hex-encoded SHA-256 digest.
	_, _ = hex.Decode(stripe[:], []byte(key[len(key)-2:]))
	return &cacheLocks[stripe[0]]
}

func swapRecord(ctx context.Context, store Store, key string, old, next []byte, ttl time.Duration) error {
	if a, ok := store.(*casStoreAdapter); ok {
		return a.swap(ctx, key, old, next, ttl)
	}
	mu := cacheLock(key)
	mu.Lock()
	defer mu.Unlock()
	if old != nil {
		current, found, err := store.Get(ctx, key)
		if err != nil {
			return err
		}
		if !found || !bytes.Equal(old, current) {
			return ErrConflict
		}
	}
	if next == nil {
		return store.Delete(ctx, key)
	}
	return store.Set(ctx, key, next, ttl)
}

func revokeRecord(ctx context.Context, store Store, key string) error {
	if _, ok := store.(*casStoreAdapter); !ok {
		mu := cacheLock(key)
		mu.Lock()
		defer mu.Unlock()
	}
	return store.Delete(ctx, key)
}

func (a *casStoreAdapter) Delete(ctx context.Context, key string) error {
	if a.store == nil {
		return errors.New("session: CAS store is nil")
	}
	k := a.storageKey(key)
	for range casMaxAttempts {
		old, err := a.store.Get(ctx, k)
		if err != nil {
			return err
		}
		if old == nil {
			return nil
		}
		ok, err := a.store.CompareAndSwap(ctx, k, old, nil, 0)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
	}
	return ErrConflict
}
