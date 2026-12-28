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

On overlapping misses, callers sharing the same store pointer, key and Go result type share one loader. Reuse a namespace wrapper within a tenant if you want those requests to share work. Separate wrappers, separate stores and stores passed by value run independent loaders. A waiting caller can cancel its own context. Give the original loader a deadline too. Its result or error goes to all the remaining waiters in that process.

On v0.8.0, the in-flight lookup uses only the key string across stores. Always include the tenant and data source in the key, especially when running different Forest versions together.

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

## Batch concurrent Redis reads

When several requests read different Redis keys at the same time, [NewPipelinedRedis](/reference/cache#NewPipelinedRedis) can group those reads into fewer network round trips. Every caller still waits for a Redis reply. This option adds no local cache and leaves writes and invalidation on the normal client.

```go
// Requires Forest after v0.8.0.
shared, err := cache.NewPipelinedRedis(cache.RedisConfig{
    Client: redisClient, Prefix: "prod:directory:",
})
if err != nil {
    return err
}
```

This constructor uses the experimental blocking auto-pipeline in go-redis. A supplied client owns the shared pipeline and its first pipeline configuration applies. Close the client at application shutdown. If you supply an address instead, Forest owns the client and you should close the store. Compare throughput and p99 latency at your normal concurrency before switching. A single caller has few opportunities to batch.

## Share Redis connections under high concurrency

The optional `github.com/nuulabhq/goforest/cache/rediscache` package uses rueidis to share two pipelined connections to one Redis primary. Every read still reaches Redis. Create one store at startup, reuse it across requests and close it when the application stops.

```go
// Requires Forest after v0.8.0.
package main

import (
    "context"
    "fmt"
    "log"
    "time"

    "github.com/nuulabhq/goforest/cache/rediscache"
)

func main() {
    store, err := rediscache.New(rediscache.Config{
        Address: "127.0.0.1:6379", Prefix: "demo:trails:",
    })
    if err != nil { log.Fatal(err) }
    defer store.Close()
    ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
    defer cancel()
    if err := store.Set(ctx, "cedar", []byte("open"), time.Minute); err != nil {
        log.Print(err)
        return
    }
    value, found, err := store.GetString(ctx, "cedar")
    fmt.Println(value, found, err)
}
```

Run the example with a disposable Redis server on port 6379. Expect `open true <nil>`. Use `Get` for a mutable byte slice or `GetString` for text. Both return `found=false` and a nil error on a miss. An error indicates a failed read.

When a page needs several independent values, `store.GetStrings(ctx, "cedar", "fir", "cedar")` returns one `StringResult` per argument in order. Check `Found` before using `Value`, since a stored empty string is a hit. Each key still gets its own Redis command, including repeats. The store sends up to 128 reads together and returns no partial list on error. Use a transaction if you need a consistent snapshot.

### Choose one or two pipelines

Keep the default two pipelines when a large value or a slow command might delay other callers. If most reads return small values and arrive together, try adding `SinglePipeline: true` to the configuration above. One socket can combine more commands per write. The driver keeps the same total queue capacity. Every key still reaches Redis, and a supplied `Client` keeps its own connection settings.

Measure with your actual mix of hits, misses and large values. Compare throughput, p99 and p99.9 separately. A faster median can hide a few requests waiting behind a large reply. The two modes share the same key format, so switching back only requires recreating the store.

From a Forest checkout, run this comparison against a disposable Redis instance. The benchmark writes temporary keys, varies the key on each read and checks each result. With four Go processors it compares eight and 64 readers.

```bash
FOREST_TEST_REDIS_URL=redis://127.0.0.1:6379/6 \
  go test ./cache/rediscache -run '^$' -bench '^BenchmarkGetStringPipelines$' -cpu=4 -benchmem -count=5
```

### Bound outstanding reads

Set `MaxActiveReads` to limit outstanding GET commands per store. For example, with a limit of 64, a 65th simultaneous call returns `rediscache.ErrReadBusy` before contacting Redis. Batches use one slot per key, split at the configured limit and fail if the next batch cannot fit. Treat overload as a separate error from a missing key. For an authentication lookup, fail closed and return a temporary service error. Zero leaves admission to the driver. In bounded mode a canceled caller returns promptly. A worker holds the slots until the driver drains the reply. This adds a goroutine for a cancelable call. Set an I/O timeout on a supplied client. Other commands and writes share the driver and are outside this read limit.

Leave `DisableTCPNoDelay` off initially. Setting it to true allows TCP to combine small writes. Measure p99 as well as throughput with your actual network and payload sizes. Delayed acknowledgments can slow down sparse traffic or larger requests.

`New` connects immediately. Set `Username`, `Password`, `DB` and `TLSConfig` for your deployment. The built-in client disables client-side caching and retries, sets a five-second I/O timeout and targets a single primary. Redis Cluster is unsupported. A queued write can still execute after cancellation. A caller-supplied `Client` keeps its own settings and must be closed by its owner.

### Scope eviction to one tenant

Use distinct, non-overlapping prefixes. Calling `Clear` on a `cache.WithNamespace` wrapper clears only its prefixed keys. Memory, both Redis stores and tiers built from them support this operation. A third-party store needs `cache.PrefixClearer` or the wrapper returns `cache.ErrPrefixClearUnsupported`. Redis scans can overlap writes, so pause writers if the namespace must be completely empty afterward.

Both Redis drivers use the same tag indexes. A shorter-lived entry cannot shorten a shared tag’s lifetime. Reserve the `tag:` key prefix for those indexes. Tagged writes and invalidation use Redis scripts to keep each operation atomic. Allow `EVAL` and the underlying key and set commands for those operations. Keep groups small because invalidation visits every member while Redis runs the script.

Deleting or overwriting a key can leave its name in a previous tag set until the index expires. Invalidating the old tag can then evict the replacement value. Include a version in the key when changing its tag membership.

## Diagnose surprising misses

A store read error or invalid cached JSON causes another load. Store write failures are ignored by the helper, so a successful response can be followed by another miss. Inspect the store, track loader duration and compare [memory statistics](/reference/cache#MemoryStore.Stats) before and after a repeated request. Loader errors and JSON serialization errors propagate to the caller.

Run the repository tests for eviction, concurrent requests and HTTP response caching.

```bash
go test -count=1 -v ./cache -run '^Test(CacheRememberAndInterceptor|LRUEvictionStatsTagsAndSingleflight)$'
```

Compare the [e-commerce catalog](/examples/01_ecommerce) with the [starter’s HTTP cache interceptor](/examples/starter). A service-level key can include domain-specific access and invalidation rules. An HTTP response cache also needs to distinguish each request variant that changes the response.
