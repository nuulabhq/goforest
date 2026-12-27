package cache_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/cache"
)

func TestNamespaceClear(t *testing.T) {
	ctx, store := t.Context(), cache.NewMemory()
	tenant := cache.WithNamespace(store, "a")
	nested := cache.WithNamespace(tenant, "maps*")
	for _, key := range []string{"a:maps*:1", "a:maps*:2", "a:maps:1", "ab:maps*:1", "other"} {
		if err := store.SetWithTags(ctx, key, []byte(key), time.Minute, "shared"); err != nil {
			t.Fatal(err)
		}
	}
	check := func(key string, want bool) {
		t.Helper()
		if _, hit, err := store.Get(ctx, key); err != nil || hit != want {
			t.Fatalf("Get(%q) hit = %v, error = %v, want hit = %v", key, hit, err, want)
		}
	}
	if err := nested.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	check("a:maps*:1", false)
	check("a:maps*:2", false)
	check("a:maps:1", true)
	if err := tenant.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	check("a:maps:1", false)
	check("ab:maps*:1", true)
	check("other", true)

	// Reusing a cleared key must not inherit its old tag.
	if err := nested.Set(ctx, "1", []byte("new"), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := store.InvalidateTag(ctx, "shared"); err != nil {
		t.Fatal(err)
	}
	check("a:maps*:1", true)
	check("other", false)
}

func TestNamespaceClearUnsupported(t *testing.T) {
	ctx, store := t.Context(), cache.NewMemory()
	if err := store.Set(ctx, "other:key", []byte("keep"), time.Minute); err != nil {
		t.Fatal(err)
	}
	// Expose only the required Store methods.
	ns := cache.WithNamespace(struct{ cache.Store }{store}, "tenant")
	if err := ns.Clear(ctx); !errors.Is(err, cache.ErrPrefixClearUnsupported) {
		t.Fatalf("expected ErrPrefixClearUnsupported, got %v", err)
	}
	if _, hit, err := store.Get(ctx, "other:key"); err != nil || !hit {
		t.Fatalf("unrelated key hit = %v, error = %v", hit, err)
	}
}
