# Build a GraphQL catalog

Serve a catalog through a typed query, update a title through a guarded mutation and return a computed field only when the client requests it.

## Start with the client operation

A catalog screen shows a book's identifier and title. The details screen also needs a shelf label derived from the book. One GraphQL operation can serve both screens. The client decides whether to include the extra field with a variable.

```graphql
query BookCard($id: Int!, $details: Boolean!) {
  card: book(id: $id) {
    id
    title
    shelf @include(if: $details)
  }
}
```

The root resolver is registered under `book`. The response key is `card` because the client supplied an alias. The argument struct binds `id` using its JSON tag. The returned Go type supplies the ordinary fields. The computed `shelf` field receives that Go value as its parent.

## Register a catalog backed by a repository

Define the public model and the two repository operations the API uses. Make a Forest guard mandatory for renames and pass the authenticated request context through to storage. A computed shelf field can derive its result from the returned book.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/graphql"
)

type Book struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
}
type Lookup struct {
	ID int `json:"id" validate:"required,gt=0"`
}
type Rename struct {
	ID    int    `json:"id" validate:"required,gt=0"`
	Title string `json:"title" validate:"required,min=3"`
}
type Catalog interface {
	Book(context.Context, int) (Book, error)
	Rename(context.Context, int, string) (Book, error)
}

func CatalogModule(repository Catalog, editor forest.Guard) *forest.Module {
	s := graphql.NewSchema()
	graphql.Query(s, "book", func(c *forest.Ctx, args Lookup) (Book, error) {
		return repository.Book(c.Context(), args.ID)
	})
	graphql.Mutation(s, "renameBook", func(c *forest.Ctx, args Rename) (Book, error) {
		return repository.Rename(c.Context(), args.ID, args.Title)
	}, graphql.WithGuards(editor))
	graphql.FieldResolver(s, "shelf", func(_ *forest.Ctx, b Book, _ graphql.NoArgs) (string, error) {
		return "Outdoors / " + b.Title, nil
	})
	return graphql.Module(graphql.ModuleOptions{Schema: s})
}
```

Add `CatalogModule(repository, editor)` to the slice passed to `forest.New`. The edit guard must establish the caller's identity and check permission to change books. Pass a caller-specific dependency into the repository when access also depends on the selected record. A Go request context alone carries only the identity information your application explicitly placed on it.

Submit this operation at `/graphql` as an authorized editor. Requesting just the two changed fields keeps the mutation response small.

```graphql
mutation {
  renameBook(id: 7, title: "Trail Notes") { id title }
}
```

Use `{"id":7,"details":true}` as variables for the original `BookCard` query. A title shorter than three characters should produce a GraphQL error and leave the stored record unchanged.

## Read the response as a client

With `details` enabled the successful query returns this data object.

```json
{
  "card": {
    "id": 7,
    "title": "Trail Notes",
    "shelf": "Outdoors / Trail Notes"
  }
}
```

When `details` is false, the key disappears. A client decoding into a string field alone cannot distinguish an omitted shelf from a shelf containing an empty string. Check key presence as this test does if your view needs to tell those states apart.

## Adopt the schema in a Forest application

For a small application, create a [Schema](/reference/graphql#Schema) once and pass it to [Module](/reference/graphql#Module). For several feature modules, define a resolver type implementing `Register(*graphql.Schema)`. Its constructor can take a catalog repository. Add the constructor to `ModuleOptions.Resolvers` and register the repository as a Forest provider. GraphQL builds the resolver and registers its operations during initialization.

Each [FieldResolver](/reference/graphql#FieldResolver) belongs to a parent Go type. Use the same type returned by the root resolver. A separate response struct with identical fields is still a distinct type. For lists, read [request-scoped data loaders](/docs/graphql/data-loaders) before issuing one database query per parent.

## Check paths, permissions and error payloads

The GraphQL module skips the global prefix. A client can call `/graphql` even when ordinary controllers use `/api`. To serve GraphQL at `/api/graphql`, set `ModuleOptions.Path` explicitly. The schema endpoint follows the same path with `/sdl` appended.

The repository example applies [WithGuards](/reference/graphql#WithGuards) to the mutation. Enforce ownership in the repository operation as well. The local fixture below isolates title validation from the access policy. Without `UseHTTPStatusCodes`, GraphQL execution errors can accompany HTTP 200. Test both the HTTP envelope and the GraphQL error code.

```bash
go test ./graphql -run TestGraphQLQueriesFragmentsDirectivesGuardsIntrospectionAndPlayground -v
```

Continue to [operation policy](/docs/graphql/operation-policy) to control query cost, trusted documents and schema visibility.

## Exercise the read and write paths

Save `catalog_test.go` and run `go test -v /path/to/catalog_test.go` from the Forest checkout. The in-memory title stands in for a repository. The mutex protects it across requests.

```go
package example_test

import (
	"sync"
	"testing"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/graphql"
	foresttest "github.com/nuulabhq/goforest/testing"
)

type Book struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
}

func TestBookCard(t *testing.T) {
	type lookup struct {
		ID int `json:"id" validate:"required,gt=0"`
	}
	type rename struct {
		Title string `json:"title" validate:"required,min=3"`
	}
	var mu sync.RWMutex
	book := Book{ID: 7, Title: "Field Notes"}
	schema := graphql.NewSchema()
	graphql.Query(schema, "book", func(_ *forest.Ctx, in lookup) (Book, error) {
		mu.RLock()
		defer mu.RUnlock()
		if in.ID != book.ID {
			return Book{}, forest.NotFound("unknown book")
		}
		return book, nil
	})
	graphql.Mutation(schema, "renameBook", func(_ *forest.Ctx, in rename) (Book, error) {
		mu.Lock()
		defer mu.Unlock()
		book.Title = in.Title
		return book, nil
	})
	graphql.FieldResolver(schema, "shelf",
		func(_ *forest.Ctx, parent Book, _ graphql.NoArgs) (string, error) {
			return "Outdoors / " + parent.Title, nil
		})
	app := foresttest.New(t, []*forest.Module{
		graphql.Module(graphql.ModuleOptions{Schema: schema}),
	}, forest.WithGlobalPrefix("/api"))

	app.Get("/graphql/sdl").Do().ExpectStatus(200).
		ExpectBodyContains("type Book").ExpectBodyContains("renameBook")
	app.Post("/graphql").JSON(graphql.Request{
		Query: `mutation { renameBook(title:"Trail Notes") { title } }`,
	}).Do().ExpectStatus(200).ExpectBodyContains("Trail Notes")
	var rejected graphql.Response
	app.Post("/graphql").JSON(graphql.Request{
		Query: `mutation { renameBook(title:"No") { title } }`,
	}).Do().ExpectStatus(200).DecodeJSON(&rejected)
	if len(rejected.Errors) == 0 {
		t.Fatal("expected a validation error for the short title")
	}

	const card = `query BookCard($id:Int!, $details:Boolean!) {
        card: book(id:$id) { id title shelf @include(if:$details) }
    }`
	for _, show := range []bool{false, true} {
		var resp graphql.Response
		app.Post("/graphql").JSON(graphql.Request{
			Query: card, OperationName: "BookCard",
			Variables: map[string]any{"id": 7, "details": show},
		}).Do().ExpectStatus(200).DecodeJSON(&resp)
		if len(resp.Errors) != 0 {
			t.Fatal(resp.Errors)
		}
		data := resp.Data.(map[string]any)["card"].(map[string]any)
		shelf, present := data["shelf"]
		if data["title"] != "Trail Notes" || present != show ||
			(show && shelf != "Outdoors / Trail Notes") {
			t.Fatalf("unexpected card %#v", data)
		}
	}
}
```

The first query should omit `shelf` completely. The second should contain `Outdoors / Trail Notes`. The first mutation changes the stored title. The next tries to replace it with two characters. Argument validation runs before the mutation function, so both reads still show `Trail Notes`.
