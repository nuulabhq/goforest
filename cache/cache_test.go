package cache_test

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/cache"
	foresttest "github.com/nuulabhq/goforest/testing"
)

func TestCacheRememberAndInterceptor(t *testing.T) {
	store := cache.NewMemory()
	var calls atomic.Int32
	v1, err := cache.Remember(context.Background(), store, "k1", time.Minute, func(context.Context) (string, error) {
		calls.Add(1)
		return "pine", nil
	})
	if err != nil || v1 != "pine" {
		t.Fatalf("Remember 1: %v %q", err, v1)
	}
	v2, _ := cache.Remember(context.Background(), store, "k1", time.Minute, func(context.Context) (string, error) {
		calls.Add(1)
		return "oak", nil
	})
	if v2 != "pine" || calls.Load() != 1 {
		t.Fatalf("expected cached value 'pine' with 1 call, got %q (%d)", v2, calls.Load())
	}

	var hits atomic.Int32
	mod := forest.NewModule("cached").
		Controllers(&cachedCtrl{store: store, hits: &hits})
	ta := foresttest.New(t, []*forest.Module{mod})

	ta.Get("/trees").Do().ExpectStatus(http.StatusOK).ExpectHeader("X-Cache", "MISS").ExpectBodyContains("cedar")
	ta.Get("/trees").Do().ExpectStatus(http.StatusOK).ExpectHeader("X-Cache", "HIT").ExpectBodyContains("cedar")
	if hits.Load() != 1 {
		t.Fatalf("expected handler called once due to CacheInterceptor, got %d", hits.Load())
	}
}

type cachedCtrl struct {
	store cache.Store
	hits  *atomic.Int32
}

func (c *cachedCtrl) Routes(r *forest.Router) {
	r.GET("/trees", func(ctx *forest.Ctx) error {
		c.hits.Add(1)
		return ctx.OK(map[string]string{"tree": "cedar"})
	}).Interceptors(cache.Interceptor(c.store, time.Minute))
}

func TestLRUEvictionStatsTagsAndSingleflight(t *testing.T) {
	ctx := context.Background()

	// 1. Bounded LRU eviction + Stats
	lru := cache.NewMemory(cache.MemoryConfig{MaxEntries: 2})
	_ = lru.Set(ctx, "a", []byte("1"), time.Minute)
	_ = lru.Set(ctx, "b", []byte("2"), time.Minute)
	_, _, _ = lru.Get(ctx, "a") // touch "a" so "b" becomes LRU
	_ = lru.Set(ctx, "c", []byte("3"), time.Minute) // evicts "b"

	if _, ok, _ := lru.Get(ctx, "b"); ok {
		t.Fatalf("expected LRU key 'b' to be evicted")
	}
	if _, ok, _ := lru.Get(ctx, "a"); !ok {
		t.Fatalf("expected recently used key 'a' to remain")
	}
	st := lru.Stats()
	if st.Evictions != 1 || st.Hits < 2 || st.Misses < 1 || st.Entries != 2 {
		t.Fatalf("unexpected cache stats: %+v", st)
	}

	// 2. Cache Tags + InvalidateTag
	tagged := cache.NewMemory()
	_ = tagged.SetWithTags(ctx, "u:1", []byte("alice"), time.Minute, "users", "team:1")
	_ = tagged.SetWithTags(ctx, "u:2", []byte("bob"), time.Minute, "users", "team:2")
	_ = tagged.SetWithTags(ctx, "p:1", []byte("post"), time.Minute, "posts")

	if err := tagged.InvalidateTag(ctx, "users"); err != nil {
		t.Fatalf("InvalidateTag: %v", err)
	}
	if _, ok, _ := tagged.Get(ctx, "u:1"); ok {
		t.Fatalf("expected u:1 invalidated by tag 'users'")
	}
	if _, ok, _ := tagged.Get(ctx, "u:2"); ok {
		t.Fatalf("expected u:2 invalidated by tag 'users'")
	}
	if _, ok, _ := tagged.Get(ctx, "p:1"); !ok {
		t.Fatalf("expected unrelated key p:1 to remain")
	}

	// 3. Singleflight stampede protection: 20 concurrent misses -> 1 loader call!
	sfStore := cache.NewMemory()
	var loaderRuns atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			val, err := cache.Remember(ctx, sfStore, "hot:key", time.Minute, func(context.Context) (string, error) {
				loaderRuns.Add(1)
				time.Sleep(25 * time.Millisecond)
				return "computed-once", nil
			})
			if err != nil || val != "computed-once" {
				t.Errorf("Remember singleflight: got %q err=%v", val, err)
			}
		}()
	}
	wg.Wait()
	if loaderRuns.Load() != 1 {
		t.Fatalf("expected singleflight to coalesce 20 misses into 1 loader call, got %d", loaderRuns.Load())
	}

	// 4. L1 + L2 TieredStore backfill & Namespace isolation
	l1 := cache.NewMemory()
	l2 := cache.NewMemory()
	_ = l2.Set(ctx, "shared", []byte("from-l2"), time.Minute)
	tiered := cache.NewTiered(l1, l2, time.Minute)

	got, ok, err := tiered.Get(ctx, "shared")
	if err != nil || !ok || string(got) != "from-l2" {
		t.Fatalf("expected L2 hit, got %q ok=%v err=%v", string(got), ok, err)
	}
	if gotL1, okL1, _ := l1.Get(ctx, "shared"); !okL1 || string(gotL1) != "from-l2" {
		t.Fatalf("expected L1 automatically backfilled from L2")
	}

	nsA := cache.WithNamespace(l1, "tenantA")
	nsB := cache.WithNamespace(l1, "tenantB")
	_ = nsA.Set(ctx, "k", []byte("A"), time.Minute)
	_ = nsB.Set(ctx, "k", []byte("B"), time.Minute)
	vA, _, _ := nsA.Get(ctx, "k")
	vB, _, _ := nsB.Get(ctx, "k")
	if string(vA) != "A" || string(vB) != "B" {
		t.Fatalf("namespace isolation failed: A=%q B=%q", string(vA), string(vB))
	}
}
