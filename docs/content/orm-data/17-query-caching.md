# Cache query results and invalidate them

Cache a public trail list by park, invalidate it after an edit and choose between query caching and a shared application loader.

## Define an acceptable stale response

A visitor browsing the public directory can tolerate a list that is 30 seconds old. A booking worker checking the last available permit needs the database's current decision. Start with a read that has a clear owner, a small response and an explicit freshness window.

Forest has two useful entry points. [QueryBuilder.Cache](/reference/orm#QueryBuilder.Cache) stores the slice produced by `All`. [cache.Remember](/reference/cache#Remember) can store a complete application result and coalesce simultaneous loads of the same key in one process. Choose one owner for the cached data. Stacking both on the same list gives you two expiration policies and two invalidation paths.

## Attach a store to a query

Start with a fixed public projection. The query always returns the first 25 visible trails sorted by name and ID. The park, representation version and sort order are encoded into its custom key. New filters will need their own key components.

```go
package example

import (
	"context"
	"fmt"
	"time"

	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/orm"
)

type Trail struct {
	orm.SoftDeleteModel
	ParkID    int64
	Name      string
	Published bool
}

type Directory struct {
	Repo  *orm.Repository[Trail]
	Store cache.Store
}

func listKey(parkID int64) string {
	return fmt.Sprintf("v1:park:%d:published:name:25", parkID)
}

func (d Directory) Public(ctx context.Context, parkID int64) ([]Trail, error) {
	return d.Repo.Query().Select("id", "park_id", "name", "published").
		WhereEq("park_id", parkID).WhereEq("published", true).
		OrderBy("name", orm.Asc).OrderBy("id", orm.Asc).Limit(25).
		WithCacheStore(d.Store).Cache(30*time.Second, listKey(parkID)).All(ctx)
}

func (d Directory) Invalidate(ctx context.Context, parkID int64) error {
	return d.Store.Delete(ctx, "orm:"+d.Repo.Schema().Table+":"+listKey(parkID))
}
```

Supply a non-nil store when constructing the directory. For one instance, configure a bounded [memory store](/reference/cache#NewMemory). Keep the instance for the application's lifetime.

```go
store := cache.NewMemory(cache.MemoryConfig{MaxEntries: 1000})
directory := Directory{Repo: orm.NewRepository[Trail](engine), Store: store}
```

Call `directory.Public(ctx, 7)` twice. On a cold store, the first read queries the database and caches JSON. The second can return from the cache. Inspect `store.Stats()` for a miss followed by a hit. A hit skips the SQL query, `AfterFind` and all preload work. Fields excluded from JSON are absent after decoding. Use a dedicated response type if the resulting zero values would be misleading.

## Evict after a committed change

A publication change can add or remove a row from the first page. After the database transaction succeeds, call `directory.Invalidate(ctx, 7)`. Forest prefixes custom query keys with `orm:<table>:`. The example obtains the actual table name from the repository instead of assuming the pluralization rule.

If deleting the cache entry fails, the database may already contain the new value. Report the invalidation failure separately and retry it without repeating the write. Moving a trail between parks requires clearing both lists. A concurrent reader can still refill the cache with an old value during an edit. Use short expiration or versioned keys where that race matters.

## Understand the key boundary

- `Cache(ttl)` derives its key from the base table, SQL text and JSON-encoded arguments. It omits preload configuration, database connection identity and session settings.
- `Cache(ttl, key)` uses the supplied suffix in place of the SQL and arguments. A constant key such as `"featured"` would make every park share one result.
- [WithCacheStore](/reference/orm#WithCacheStore) sets an engine default. The builder can also supply a store. A store alone does not enable caching. Set a positive query TTL.
- Forest v0.7.0 bypasses both cache lookup and publication for [locked rows](/docs/orm-data/row-locking) and transaction-bound reads, including [row security](/docs/orm-data/row-security). Existing entries can still be stale after a commit. Invalidate them explicitly.
- On v0.6.1, omit `Cache` on those queries. Otherwise an earlier entry can hide a transaction's own writes, or a read can publish a change that later rolls back.

## Cache a composed response instead

When building a landing page from several sources, call `cache.RememberWithTags` with an application key and tags such as `park:7`. Check whether the store implements [Tagger](/reference/cache#Tagger) before depending on tag eviction. This helper writes the tagged entry after successful reads as well as misses, which can refresh its lifetime. Overlapping misses share a loader for the same store pointer, key and result type. Include application and tenant identity in the key. Deployments on v0.8.0 share in-flight work by key alone across stores.

```bash
go test ./orm -run 'TestORMQueryCacheAndOptimisticLocking|TestTransactionBypassesQueryCache|TestForUpdateBypassesCacheAndReplicas' -v
go test ./cache -run 'TestLRUEvictionStatsTagsAndSingleflight|TestCacheRememberAndInterceptor' -v
```
