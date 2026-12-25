# Batch GraphQL field lookups

Serve a nested field for a page of records through a request-local loader, tune the batch window and avoid carrying cached data into the next request.

## Count the work behind a nested field

A catalog query returns 40 books written by five authors. Resolving `authorName` with an independent lookup for every book can turn one catalog read into 41 database calls. Two different optimizations help.

**Memoization** lets a later lookup for an author reuse a successful result. **Batching** collects simultaneous requests for different authors so a repository can fetch them with one operation. A loader can memoize without batching, which makes it possible to test each property independently.

Forest's GraphQL executor resolves list elements concurrently when the element type has field resolvers. [UseDataLoader](/reference/graphql#UseDataLoader) shares a named loader on the current `*forest.Ctx`. Calling `NewDataLoader` inside each individual field resolver would give each book its own cache and batch.

## Load names for a page of books

Let the repository load authors by a set of IDs. The loader uses a single name for one projection of an author, across all books in the current request. The callback places its own deadline on the database work.

```go
package example

import (
	"context"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/graphql"
)

type Book struct {
	Title    string `json:"title"`
	AuthorID int    `json:"authorId"`
}
type Page struct {
	Limit int `json:"limit" validate:"required,min=1,max=100"`
}
type Library interface {
	Books(context.Context, int) ([]Book, error)
	AuthorNames(context.Context, []int) (map[int]string, error)
}

func RegisterLibrary(s *graphql.Schema, lib Library) {
	graphql.Query(s, "books", func(c *forest.Ctx, page Page) ([]Book, error) {
		return lib.Books(c.Context(), page.Limit)
	})
	fetch := func(ctx context.Context, ids []int) (map[int]string, error) {
		ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		return lib.AuthorNames(ctx, ids)
	}
	graphql.FieldResolver(s, "authorName", func(c *forest.Ctx, b Book, _ graphql.NoArgs) (string, error) {
		names := graphql.UseDataLoader(c, "catalog.authorName", fetch,
			graphql.WithBatchWindow(300*time.Microsecond), graphql.WithMaxBatch(50))
		return names.Load(c.Context(), b.AuthorID)
	})
}
```

Register this on the schema before passing it to `graphql.Module`. Try the same query with and without `authorName`.

```graphql
query Shelf {
  books(limit: 40) { title authorName }
}
```

Selecting only titles should make zero author calls. With author names selected, each group of concurrent keys can share one batch. Scheduling and database latency affect how many loads arrive within a window. Count the keys and calls to see whether a larger window actually helps.

When the repository uses SQL, select both the author ID and display name. Build the map by the returned ID. The first key in the request does not necessarily correspond to the first returned row. Use a composite key if the same numeric author ID can belong to different tenants in one operation.

For example, three books reference authors 7, 7 and 9. If the three lookups arrive in one window, the loader sends two distinct keys to the repository and routes the same author 7 result to both waiting fields.

```mermaid
flowchart TD
    A[Two books] --> X[Author 7]
    B[One book] --> Y[Author 9]
    X --> L[One batch]
    Y --> L
    L --> Q[Fetch 7 and 9]
    Q --> R[Fill three fields]
```

## Replace the lookup with a batch query

Turn the `ids` slice into one repository call. Filter by the authenticated tenant as well as the requested identifiers. Index the returned rows by ID. The callback returns a map, so a database returning rows in an unexpected order is harmless.

The dispatch code deduplicates keys within a pending batch, then distributes each value to the corresponding waiters. A missing map entry produces the Go zero value and can be cached. Use a pointer or an explicit `Found` flag when zero is a legitimate value. A non-nil batch error reaches all waiters and successful-cache insertion is skipped.

Give a loader a name specific to its result type, projection and access rules. The first call for that name installs the batch function and options. A later caller should agree on what the key means. After a mutation, use `Clear(key)` to force a fresh load or `Prime(key, value)` when you already have the new read model.

## Tune the window and cancellation behavior

[WithBatchWindow](/reference/graphql#WithBatchWindow) defaults to 200 microseconds. Increasing the window can combine more concurrent loads while adding latency to a lone request. [WithMaxBatch](/reference/graphql#WithMaxBatch) defaults to 100 pending entries. Dispatch can therefore happen before the timer expires.

A caller waiting in `Load` can return its context error. Delayed dispatch uses `context.WithoutCancel` to avoid cancelling the whole batch when one waiter leaves. Apply your own database timeout inside the batch callback. With a zero window the callback runs synchronously with the supplied context.

Measure the number of callback invocations and the number of distinct keys per invocation. If one query for 40 books makes five callbacks with one key each, memoization may be working even though there is no batching. Check for a zero batch window or sequential calls that wait for one result before issuing the next.

Run the concurrency test separately from the lifetime test.

```bash
go test -race ./graphql -run 'Test(DataLoaderBatchesAndCachesConcurrentLoads|GraphQLAPQTrustedDocumentsCachingETagAndUseDataLoader)$' -v
```

For a complete read path, start with [catalog resolvers](/docs/graphql/resolvers) and inspect where [response caching](/docs/graphql/operation-policy) can remove resolver calls entirely.

## Test the lifetime of a cached result

Save the example as `loader_test.go` and run `go test -v /path/to/loader_test.go` from the Forest checkout. It deliberately disables the batch timer. A second alias in the same request exercises memoization without depending on goroutine timing.

```go
package example_test

import (
	"context"
	"sync/atomic"
	"testing"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/graphql"
	foresttest "github.com/nuulabhq/goforest/testing"
)

func TestCatalogLoaderLifetime(t *testing.T) {
	type volume struct {
		AuthorID int `json:"authorId"`
	}
	var calls atomic.Int32
	fetch := func(ctx context.Context, ids []int) (map[int]string, error) {
		calls.Add(1)
		found := make(map[int]string, len(ids))
		for _, id := range ids {
			if id == 8 {
				found[id] = "Rae"
			}
		}
		return found, nil
	}
	schema := graphql.NewSchema()
	graphql.Query(schema, "volume", func(_ *forest.Ctx, _ graphql.NoArgs) (volume, error) {
		return volume{AuthorID: 8}, nil
	})
	graphql.FieldResolver(schema, "authorName",
		func(c *forest.Ctx, v volume, _ graphql.NoArgs) (string, error) {
			loader := graphql.UseDataLoader(c, "catalog.authorName", fetch,
				graphql.WithBatchWindow(0))
			return loader.Load(c.Context(), v.AuthorID)
		})
	app := foresttest.New(t, []*forest.Module{
		graphql.Module(graphql.ModuleOptions{Schema: schema}),
	})
	for want := int32(1); want <= 2; want++ {
		app.Post("/graphql").JSON(graphql.Request{
			Query: `{ volume { first: authorName second: authorName } }`,
		}).Do().ExpectStatus(200).
			ExpectBodyContains(`"first":"Rae"`).ExpectBodyContains(`"second":"Rae"`)
		if got := calls.Load(); got != want {
			t.Fatalf("after request %d, got %d repository calls", want, got)
		}
	}
}
```

Expect two repository calls across two HTTP requests. With four calls, check whether both resolvers use the same context and loader name. With only one, check for a global loader or an enabled response cache. Remove a response cache when measuring whether the field resolver itself ran.
