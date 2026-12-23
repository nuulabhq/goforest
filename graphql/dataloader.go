package graphql

import (
	"context"
	"sync"
	"time"

	"github.com/nuulabhq/goforest"
)

// BatchFunc loads a batch of keys in a single round trip (e.g. SELECT ... WHERE id IN (...)).
type BatchFunc[K comparable, V any] func(ctx context.Context, keys []K) (map[K]V, error)

type pendingLoad[K comparable, V any] struct {
	key K
	ch  chan loadResult[V]
}

type loadResult[V any] struct {
	val V
	err error
}

// DataLoader batches and memoizes concurrent Load calls within a short dispatch
// window to eliminate GraphQL N+1 queries. Create one per request (or register
// with forest.ScopedProvider).
type DataLoader[K comparable, V any] struct {
	batchFn  BatchFunc[K, V]
	wait     time.Duration
	maxBatch int

	mu      sync.Mutex
	cache   map[K]loadResult[V]
	pending []pendingLoad[K, V]
	timer   *time.Timer
}

// DataLoaderOption configures a DataLoader.
type DataLoaderOption func(*loaderConfig)

type loaderConfig struct {
	wait     time.Duration
	maxBatch int
}

// DefaultDataLoaderWait is the default batch-coalescing window for DataLoader (200µs).
// Set WithBatchWindow(0) to disable timer coalescing and dispatch immediately with
// per-request memoization.
var DefaultDataLoaderWait = 200 * time.Microsecond

// WithBatchWindow sets the coalescing delay before dispatching a batch (default 200µs; 0 = immediate).
func WithBatchWindow(d time.Duration) DataLoaderOption {
	return func(c *loaderConfig) { c.wait = d }
}

// WithMaxBatch sets the maximum number of keys per batch (default 100).
func WithMaxBatch(n int) DataLoaderOption {
	return func(c *loaderConfig) { c.maxBatch = n }
}

// NewDataLoader creates a request-scoped batching & caching DataLoader.
func NewDataLoader[K comparable, V any](fn BatchFunc[K, V], opts ...DataLoaderOption) *DataLoader[K, V] {
	cfg := loaderConfig{wait: DefaultDataLoaderWait, maxBatch: 100}
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	return &DataLoader[K, V]{
		batchFn:  fn,
		wait:     cfg.wait,
		maxBatch: cfg.maxBatch,
		cache:    make(map[K]loadResult[V]),
	}
}

// UseDataLoader returns a request-scoped DataLoader stored inside *forest.Ctx,
// creating it lazily once per HTTP request. Eliminates GraphQL N+1 boilerplate
// without needing manual per-request DI wiring.
func UseDataLoader[K comparable, V any](ctx *forest.Ctx, name string, fn BatchFunc[K, V], opts ...DataLoaderOption) *DataLoader[K, V] {
	if ctx == nil {
		return NewDataLoader(fn, opts...)
	}
	key := "forest.graphql.loader." + name
	return forest.GetOrSet(ctx, key, func() *DataLoader[K, V] {
		return NewDataLoader(fn, opts...)
	})
}

// Load returns the value for key, serving from per-loader cache if present or
// coalescing with concurrent Load calls into one BatchFunc invocation.
func (dl *DataLoader[K, V]) Load(ctx context.Context, key K) (V, error) {
	dl.mu.Lock()
	if cached, ok := dl.cache[key]; ok {
		dl.mu.Unlock()
		return cached.val, cached.err
	}

	ch := make(chan loadResult[V], 1)
	dl.pending = append(dl.pending, pendingLoad[K, V]{key: key, ch: ch})

	if dl.wait <= 0 || len(dl.pending) >= dl.maxBatch {
		if dl.timer != nil {
			dl.timer.Stop()
			dl.timer = nil
		}
		batch := dl.pending
		dl.pending = nil
		dl.mu.Unlock()
		if dl.wait <= 0 {
			dl.dispatch(ctx, batch)
		} else {
			go dl.dispatch(context.WithoutCancel(ctx), batch)
		}
	} else {
		if dl.timer == nil {
			dispatchCtx := context.WithoutCancel(ctx)
			dl.timer = time.AfterFunc(dl.wait, func() {
				dl.mu.Lock()
				batch := dl.pending
				dl.pending = nil
				dl.timer = nil
				dl.mu.Unlock()
				if len(batch) > 0 {
					dl.dispatch(dispatchCtx, batch)
				}
			})
		}
		dl.mu.Unlock()
	}

	select {
	case res := <-ch:
		return res.val, res.err
	case <-ctx.Done():
		var zero V
		return zero, ctx.Err()
	}
}

// Prime pre-populates the loader cache for key.
func (dl *DataLoader[K, V]) Prime(key K, val V) {
	dl.mu.Lock()
	dl.cache[key] = loadResult[V]{val: val}
	dl.mu.Unlock()
}

// Clear removes a key from the loader cache.
func (dl *DataLoader[K, V]) Clear(key K) {
	dl.mu.Lock()
	delete(dl.cache, key)
	dl.mu.Unlock()
}

func (dl *DataLoader[K, V]) dispatch(ctx context.Context, batch []pendingLoad[K, V]) {
	seen := make(map[K]bool, len(batch))
	keys := make([]K, 0, len(batch))
	for _, p := range batch {
		if !seen[p.key] {
			seen[p.key] = true
			keys = append(keys, p.key)
		}
	}

	vals, err := dl.batchFn(ctx, keys)
	dl.mu.Lock()
	for _, p := range batch {
		var res loadResult[V]
		if err != nil {
			res.err = err
		} else {
			res.val = vals[p.key]
			dl.cache[p.key] = res
		}
		p.ch <- res
	}
	dl.mu.Unlock()
}
