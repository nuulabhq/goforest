# Caching and invalidation

Cache a park’s trail listings, expire related results after a write and use hit counts to prove the next reader sees fresh data.

## Start with the read and write paths

A hiker opens the same park map several times. Fetching every trail from the database on each request is wasteful. At the same time, a newly posted closure should show up on both the map and the list of accessible walks. Use a key for each view and a shared tag for the park. After committing the closure, invalidate that tag.

[cache.Remember](/reference/cache#Remember) looks up a byte value and decodes JSON into the requested type. If it cannot serve a result, it calls your loader. A successful loader supplies both the return value and the bytes to store for the next reader. [RememberWithTags](/reference/cache#RememberWithTags) adds tags when the store supports them.

## Cache the count and invalidate all views

The map and list have independent entries. Invalidate the shared tag once after a successful write. The next read of each view runs its loader again.

```mermaid
flowchart TD
    W["Save the closure"] --> C["Commit succeeds"]
    C --> T["Invalidate park:cedar"]
    T --> M["Evict map count"]
    T --> L["Evict list count"]
```

A view gets its own key because map and list filters can differ. Both views share one park tag. Restrict the constructor to stores that implement [Tagger](/reference/cache#Tagger) so a change of driver cannot silently remove invalidation.

```go
package example

import (
	"context"
	"time"

	"github.com/nuulabhq/goforest/cache"
)

type ViewStore interface {
	cache.Store
	cache.Tagger
}

type Counts struct {
	Store ViewStore
	Load  func(ctx context.Context, park, view string) (int, error)
}

func (c Counts) Open(ctx context.Context, park, view string) (int, error) {
	key := "trail-count:v1:" + park + ":" + view
	return cache.RememberWithTags(ctx, c.Store, key, time.Minute,
		[]string{"park:" + park}, func(ctx context.Context) (int, error) {
			return c.Load(ctx, park, view)
		})
}

func (c Counts) Changed(ctx context.Context, park string) error {
	return c.Store.InvalidateTag(ctx, "park:"+park)
}
```

Use canonical park IDs and a fixed set of view names. Construct one `Counts` with `cache.NewMemory(cache.MemoryConfig{MaxEntries: 100})` and your repository's count function. Pass the same instance to the read and write paths.

```go
// After the database has committed a change to Cedar.
if err := counts.Changed(ctx, "cedar"); err != nil {
	log.Printf("refresh Cedar views: %v", err)
}
```

A failed invalidation leaves a window for stale reads. Retrying the original closure might repeat a committed write. Retry the invalidation separately. Even a successful invalidation can race a load already in progress. For a strict read-after-write guarantee, bypass the cache on the confirmation screen.

## Demonstrate a stale read and its fix

Save the test in `trails_test.go` and run `go test -run '^TestTrailViews$' -v` in a package that imports Forest. The simulated database is a local variable. Updating it directly lets us observe a stale read without timers or a live database.

```go
package example_test

import (
	"context"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/cache"
)

func TestTrailViews(t *testing.T) {
	ctx := context.Background()
	store := cache.NewMemory(cache.MemoryConfig{MaxEntries: 100})
	const tag = "park:cedar"
	open, loads := 7, 0

	read := func(view string) int {
		t.Helper()
		key := "trail-count:v1:cedar:" + view
		count, err := cache.RememberWithTags(ctx, store, key, time.Minute,
			[]string{tag}, func(context.Context) (int, error) {
				loads++
				return open, nil
			})
		if err != nil {
			t.Fatal(err)
		}
		return count
	}

	if read("map") != 7 || read("list") != 7 || loads != 2 {
		t.Fatal("each view should load once")
	}
	open = 6
	if read("map") != 7 || loads != 2 {
		t.Fatal("expected the old value before invalidation")
	}
	if err := store.InvalidateTag(ctx, tag); err != nil {
		t.Fatal(err)
	}
	if read("map") != 6 || read("list") != 6 || loads != 4 {
		t.Fatal("both views should reload")
	}
	stats := store.Stats()
	if stats.Hits != 1 || stats.Misses != 4 || stats.Entries != 2 {
		t.Fatalf("unexpected stats %+v", stats)
	}
}
```

Two cold views produce two misses. Reading the warm map adds one hit, and the second pair of misses proves that invalidating the park affected both views. Change the tag passed to `InvalidateTag` and rerun the test. It will fail on the first read after the write. This catches a mismatch between your key-building and invalidation code even when the store reports no error.

## Design keys for simultaneous requests

Start with a stable shape such as `trail-count:v1:cedar:map`. Add every input that can change the answer, including organization, locale, access scope, filters and representation. Canonicalize query parameters so equivalent filters produce the same key. Give incompatible response schemas different versions.

During overlapping misses, Forest shares one in-flight loader per key in the process. The key alone identifies that work, even across stores. Include the data source in the key when two stores might return different values. Waiting callers decode the first result from JSON. They wait for that loader to finish, so give the loader’s database or HTTP call a deadline. Another process has its own in-flight calls and can load the same key independently.

## Choose a freshness policy

| Requirement | Implementation | Tradeoff |
| --- | --- | --- |
| Limit memory use | [NewMemory](/reference/cache#NewMemory) with no arguments holds up to 10,000 entries and evicts least recently used items | Passing a config with `MaxEntries` at zero or below removes the cap. |
| Expire a read | Give `Remember` a positive lifetime | With the memory store, a nonpositive lifetime uses the configured default. Without a positive default, the entry has no time limit. |
| Refresh a group | Use a store implementing [Tagger](/reference/cache#Tagger) and invalidate after committing the change | The tagged helper calls `SetWithTags` on successful hits too. This can extend a frequently read entry’s expiry. |
| Retire a single result | Delete its exact key after the write | Include every variant or use a shared tag. |

For a hard freshness deadline, consider a version in the key derived from committed data. Invalidation alone cannot stop an earlier, still-running loader from publishing an old value after the change. With in-memory stores on multiple replicas, arrange for each replica to receive the update. The [event bus](/docs/batteries-ecosystem/events) only reaches local listeners.

## Put a local cache in front of Redis

Suppose each replica can serve a slightly stale public directory for five seconds. Give each process its own small memory store and configure every replica with the same Redis prefix. Use a dedicated prefix for the environment.

```go
local := cache.NewMemory(cache.MemoryConfig{MaxEntries: 100})
shared := cache.NewRedis(cache.RedisConfig{
    Client: redisClient, Prefix: "prod:directory:",
})
tiers := cache.NewTiered(local, shared, 5*time.Second)
counts := Counts{Store: tiers, Load: loadCount}
```

Here `redisClient` is an application-owned Redis client, and `loadCount` is the function from the first example. Open Cedar's map on replica A, then on B. A populates both stores. B reads Redis and copies the value into its own memory. Another read on B should now hit memory.

A [tiered read](/reference/cache#TieredStore.Get) copies bytes into memory for the configured interval. Redis does not return the remaining lifetime or tags through this interface. A backfilled entry may outlive its Redis value or survive a tag invalidation. Evict known keys on every replica for faster convergence. Use a versioned key or bypass this layer for reads that must reflect a just-committed closure.

## Diagnose surprising misses

A store read error or invalid cached JSON causes another load. Store write failures are ignored by the helper, so a successful response can be followed by another miss. Inspect the store, track loader duration and compare [memory statistics](/reference/cache#MemoryStore.Stats) before and after a repeated request. Loader errors and JSON serialization errors propagate to the caller.

Run the repository tests for eviction, concurrent requests and HTTP response caching.

```bash
go test -count=1 -v ./cache -run '^Test(CacheRememberAndInterceptor|LRUEvictionStatsTagsAndSingleflight)$'
```

Compare the [e-commerce catalog](/examples/01_ecommerce) with the [starter’s HTTP cache interceptor](/examples/starter). A service-level key can include domain-specific access and invalidation rules. An HTTP response cache also needs to distinguish each request variant that changes the response.
