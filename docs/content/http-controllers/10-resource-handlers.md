# Strict JSON and resource handlers

Accept book titles, reject unexpected keys and return a stable page from an in-memory collection. Then decide where to check tenant access, isolate writes and handle retries.

## Accept exactly the writable fields

Use **Forest v0.6.0 or later**. You can use these helpers directly in the [minimal starter](/docs/cli-deployment/starter-options#start-with-nethttp). From the checkout, run `go test -race ./cmd/forest/internal/apiexamples/shelves` for the complete book service.

```go
// Requires Forest after v0.5.0.
package books

import (
    "sync"

    "github.com/nuulabhq/goforest"
)

type CreateBook struct {
    Title string `json:"title" validate:"required,max=160"`
}

type Book struct {
    ID int `json:"id"`
    Title string `json:"title"`
}

func New() *forest.App {
    app := forest.New(nil)
    var mu sync.RWMutex
    var books []Book

    r := app.Router()
    r.POST("/books", forest.StrictJSON(func(_ *forest.Ctx, in CreateBook) (Book, error) {
        mu.Lock()
        defer mu.Unlock()
        b := Book{ID: len(books)+1, Title: in.Title}
        books = append(books, b)
        return b, nil
    })).Pipes(forest.TrimStringsPipe())

    forest.Resource(r, "/books", forest.ResourceHandlers{
        List: forest.HandleNoBody(func(c *forest.Ctx) (forest.Page[Book], error) {
            mu.RLock()
            defer mu.RUnlock()
            return forest.Paginate(c, books)
        }),
    })
    return app
}
```

Start the complete example from the checkout using `go run ./cmd/forest/internal/apiexamples/shelves`. In a second terminal, make three requests.

```bash
curl -i http://127.0.0.1:8080/books -H 'Content-Type: application/json' -d '{"title":" Pine "}'
curl -i http://127.0.0.1:8080/books -H 'Content-Type: application/json' -d '{"title":"Oak","id":1}'
curl -i 'http://127.0.0.1:8080/books?page=1&per_page=2'
```

The first creates `{"id":1,"title":"Pine"}` with status 201. The second returns 400 because the client cannot choose the ID. The list contains one record. An empty list is an array. The example starts over when you restart the process.

## Choose a decoder

| Handler | Behavior for a typed request |
| --- | --- |
| `Handle` | Bind supported input sources and use the framework's normal validation response. |
| `HandleJSON` | Require one complete non-null JSON value. Return 400 on decoding or validation failure. Extra object fields use Go's default decoding rules. |
| `StrictJSON` | Additionally reject unknown and duplicate object keys, wrong key casing and invalid UTF-8. Reject bodies over 1 MiB with 413 and nesting beyond 128 levels with 400. |

A struct defines the allowed names. Maps, interface fields and custom unmarshallers can accept other names. Keep server-owned fields out of input structs. Mark fields supplied via the URL, headers or query with `json:"-"`. Apply a smaller body limit if your application needs one. Strict request schemas in OpenAPI advertise `additionalProperties: false` for closed objects.

## Choose the routes and data boundary

`Resource` registers just the supplied operations. `List` and `Create` are GET and POST on the collection. `Get`, `Update` and `Delete` are GET, PUT and DELETE on `/:id`. You can register a route separately, as the book example does for a pipe that applies only to POST.

`Paginate` copies a page of a slice in its existing order. Apply access checks and a deterministic sort before calling it. Page numbers start at 1 and the default size is 20. A repeated or nonpositive parameter or a size above 100 yields 400. For persistent data [paginate the filtered query in the database](/docs/orm-data/pagination).

Use `TenantResource` to compare an authenticated tenant to a route parameter before binding the body. The resolver must verify the principal. Also scope each query, mutation and unique key by tenant. [Generate a tested tenant resource](/docs/cli-deployment/resource-generation) for a working example.

## Test rejection before storage

This standalone test checks the write contract using the same handler for both requests. Run the example with the chapter tests or copy it to a file ending in `_test.go`.

```go
// Requires Forest after v0.5.0.
package books

import (
    "testing"

    "github.com/nuulabhq/goforest"
    foresttest "github.com/nuulabhq/goforest/testing"
)

func TestAllowedFields(t *testing.T) {
    type Input struct {
        Name string `json:"name" validate:"required"`
    }
    app := forest.New(nil)
    defer app.Close(t.Context())
    calls := 0
    app.Router().POST("/shelves", forest.StrictJSON(func(_ *forest.Ctx, in Input) (Input, error) {
        calls++
        return in, nil
    }))
    foresttest.TestResource(t, app,
        foresttest.ResourceCase{Method: "POST", Path: "/shelves", Body: `{"name":"A","name":"B"}`, Status: 400},
        foresttest.ResourceCase{Method: "POST", Path: "/shelves", Body: `{"name":"A"}`, Status: 201},
    )
    if calls != 1 {
        t.Fatalf("expected one write, got %d", calls)
    }
}
```

## Separate retries from atomic writes

For a retryable write, attach `route.Interceptors(forest.Idempotent(service, verifiedScope))` after authentication. Supply an `*idempotency.Service` and a scope function that returns a stable, unambiguous tenant and user identity. Use a shared store across processes and keep the lock alive longer than the longest write. Requests need one `Idempotency-Key` header.

For a database change, `forest.Transaction` returns a value only after the manager succeeds. Pass its callback context into every repository operation.

```go
// Requires Forest after v0.5.0.
package checkout

import (
    "context"

    "github.com/nuulabhq/goforest"
    "github.com/nuulabhq/goforest/orm"
)

func Save(ctx context.Context, db *orm.Engine, insert func(context.Context) (int64, error), audit func(context.Context, int64) error) (int64, error) {
    return forest.Transaction(ctx, db, func(tx context.Context) (int64, error) {
        id, err := insert(tx)
        if err != nil {
            return 0, err
        }
        return id, audit(tx, id)
    })
}
```

Test a failed audit write and verify that the insert rolled back. A response cache alone cannot guarantee exactly-once execution if a process exits after commit. For durable retries, store a tenant-scoped unique request key and result in the same transaction. For external effects, use a [transactional outbox](/docs/reliability-standalone).
