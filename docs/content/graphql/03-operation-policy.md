# Control GraphQL operations

Publish approved GraphQL operations, constrain how much work their variables can request and choose the errors a client should handle.

## Identify which work to bound

A book search can be inexpensive with two rows and expensive with two hundred. The document can remain identical while the caller changes pagination variables. A trusted document list controls which operations are available. A complexity budget evaluates what a particular invocation could cost. Apply both when a small set of client operations accepts variable limits.

New schemas start with [DefaultSecurityConfig](/reference/graphql#DefaultSecurityConfig). The defaults allow depth 10, complexity 500 and 15 aliases. Introspection starts enabled. `SetSecurity` replaces the configuration as a whole. Start from the defaults before changing one field, since zero-valued numeric limits do not enforce a positive ceiling.

## Publish a trusted query

Keep the document alongside the client release manifest. The server and the client need the same identifier for the exact text, including whitespace. A count limit on the resolver constrains database reads independently of the query budget.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/graphql"
)

const Shelf = `query Shelf($n:Int!) { books(limit:$n) { title } }`

type Book struct {
	Title string `json:"title"`
}
type Page struct {
	Limit int `json:"limit" validate:"required,gt=0,lte=100"`
}

func ShelfModule(list func(context.Context, int) ([]Book, error)) *forest.Module {
	s := graphql.NewSchema()
	graphql.Query(s, "books", func(c *forest.Ctx, p Page) ([]Book, error) {
		return list(c.Context(), p.Limit)
	}, graphql.WithComplexity(5))

	limits := graphql.DefaultSecurityConfig()
	limits.MaxComplexity = 12
	limits.DisableIntrospection = true
	off := false
	return graphql.Module(graphql.ModuleOptions{
		Schema: s, Security: &limits, UseHTTPStatusCodes: true,
		Playground: &off, ExposeSDL: &off,
		PersistedQueries: graphql.PersistedQueryConfig{
			TrustedOnly:      true,
			TrustedDocuments: map[string]string{graphql.HashQuery(Shelf): Shelf},
		},
	})
}
```

Let your client send the operation name, identifier and variables. This Go fragment constructs the body for a POST to `/graphql`. A browser client can read the identifier from its build manifest.

```go
request := graphql.Request{
	OperationName: "Shelf",
	Variables: map[string]any{"n": 5},
	Extensions: map[string]any{"persistedQuery": map[string]any{
		"version": 1, "sha256Hash": graphql.HashQuery(Shelf),
	}},
}
```

With these settings a successful request returns the selected book titles under `data.books`. A request for eight titles exceeds this operation's configured budget. A new document text needs its own trusted entry before deployment. Use a separate authentication guard when records are user-specific.

## Interpret the cost score

[WithComplexity](/reference/graphql#WithComplexity) supplies a field weight. The example charges five units for `books` and multiplies the nested `title` cost by the requested list size. A limit of two has cost seven. A limit of fifty has cost 55.

The walker recognizes `limit`, `first`, `last`, `take`, `perPage` and `per_page` as multipliers. Validate page size independently in your argument type. A custom argument such as `count` does not automatically carry the same cost behavior. The execution time also depends on indexes and [batch loading](/docs/graphql/data-loaders).

## Roll out trusted documents

Automatic persisted queries and trusted documents share a request extension, but have different registration behavior. With standard APQ enabled, a hash-only miss returns `PERSISTED_QUERY_NOT_FOUND` with HTTP 200. The client can resend the exact document and matching identifier. Forest verifies the pair and stores it in that process.

With `TrustedOnly` the application supplies the approved map. Unknown documents return `PERSISTED_QUERY_NOT_ALLOWED`. During a rolling upgrade, install both old and new client documents before releasing the client change. Remove old entries after traffic has moved. Keep field guards and repository authorization because an approved document can still target another user's record.

## Distinguish policy from caching

Persisted documents store query text. Response caching stores data. A cache hit can bypass resolver execution entirely. Only enable [cache hints](/reference/graphql#WithCacheControl) when the response is safe for every caller that can share its cache key.

The response key includes the document, operation name and variables. A private entry also incorporates a nonempty bearer token. Cookie identity, tenant headers and locale headers are absent from this calculation. Leave response caching off for data that varies on those inputs. When diagnosing a stale response, check for `X-GraphQL-Cache: HIT` and repeat the request with a second test identity to verify isolation.

Turning off introspection is separate from serving the SDL endpoint and playground. The example explicitly disables all three. Use `UseHTTPStatusCodes` to surface the authorization and validation statuses demonstrated above.

```bash
go test ./graphql -run 'Test(GraphQLSecurityGuardrailsDeprecationAndStrictHTTPStatus|GraphQLAPQTrustedDocumentsCachingETagAndUseDataLoader)$' -v
```

## Exercise an approved query at its cost limit

Save `operations_test.go` and run `go test -v /path/to/operations_test.go` from the Forest repository root. The document is approved before the application starts. Each operation sends only the registered identifier and its variables.

```go
package example_test

import (
	"sync/atomic"
	"testing"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/graphql"
	foresttest "github.com/nuulabhq/goforest/testing"
)

func TestBookOperationPolicy(t *testing.T) {
	type row struct {
		Title string `json:"title"`
	}
	type args struct {
		Limit int `json:"limit" validate:"required,gt=0,lte=100"`
	}
	var calls atomic.Int32
	schema := graphql.NewSchema()
	graphql.Query(schema, "books", func(_ *forest.Ctx, a args) ([]row, error) {
		calls.Add(1)
		return []row{{Title: "Cedar"}}, nil
	}, graphql.WithComplexity(5))
	const document = `query Shelf($n:Int!) { books(limit:$n) { title } }`
	id := graphql.HashQuery(document)
	security := graphql.DefaultSecurityConfig()
	security.MaxComplexity = 12
	security.DisableIntrospection = true
	off := false
	app := foresttest.New(t, []*forest.Module{graphql.Module(graphql.ModuleOptions{
		Schema: schema, Security: &security, UseHTTPStatusCodes: true,
		Playground: &off, ExposeSDL: &off,
		PersistedQueries: graphql.PersistedQueryConfig{
			TrustedOnly: true, TrustedDocuments: map[string]string{id: document},
		},
	})})
	request := func(n int) graphql.Request {
		return graphql.Request{
			OperationName: "Shelf", Variables: map[string]any{"n": n},
			Extensions: map[string]any{"persistedQuery": map[string]any{
				"version": 1, "sha256Hash": id,
			}},
		}
	}
	app.Post("/graphql").JSON(request(2)).Do().ExpectStatus(200).ExpectBodyContains("Cedar")
	app.Post("/graphql").JSON(request(7)).Do().ExpectStatus(200)
	app.Post("/graphql").JSON(request(8)).Do().ExpectStatus(400).
		ExpectBodyContains("QUERY_COMPLEXITY_EXCEEDED")
	app.Post("/graphql").JSON(request(50)).Do().ExpectStatus(400).
		ExpectBodyContains("QUERY_COMPLEXITY_EXCEEDED")
	app.Post("/graphql").JSON(graphql.Request{Query: "{ books(limit:1) { title } }"}).
		Do().ExpectStatus(403).ExpectBodyContains("PERSISTED_QUERY_NOT_ALLOWED")
	if calls.Load() != 2 {
		t.Fatalf("expected two resolver invocations, got %d", calls.Load())
	}
}
```

The same approved operation succeeds for two requested rows and fails for fifty. Seven and eight exercise the exact boundary. The final request selects a single row, but its text differs from the registered document. Forest rejects it before evaluating its low cost.
