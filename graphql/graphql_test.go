package graphql_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/graphql"
	foresttest "github.com/nuulabhq/goforest/testing"
)

/* ───────────────────────── Domain & Resolver ───────────────────────── */

type Author struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

type Article struct {
	ID       int    `json:"id"`
	AuthorID int    `json:"authorId"`
	Title    string `json:"title"`
}

type AuthorStore struct {
	mu       sync.RWMutex
	authors  map[int]Author
	articles []Article
}

func NewAuthorStore() *AuthorStore {
	return &AuthorStore{
		authors: map[int]Author{
			1: {ID: 1, Name: "Paul Bunyan", Role: "admin"},
			2: {ID: 2, Name: "Timber Gopher", Role: "member"},
		},
		articles: []Article{
			{ID: 10, AuthorID: 1, Title: "Chopping Boilerplate"},
			{ID: 11, AuthorID: 1, Title: "Pure Go GraphQL"},
			{ID: 12, AuthorID: 2, Title: "Forest ORM Deep Dive"},
		},
	}
}

type BlogResolver struct {
	store *AuthorStore
	jwt   *auth.JWT
}

func NewBlogResolver(store *AuthorStore, jwt *auth.JWT) *BlogResolver {
	return &BlogResolver{store: store, jwt: jwt}
}

type GetAuthorArgs struct {
	ID int `json:"id" validate:"required,gt=0"`
}

type CreateArticleArgs struct {
	AuthorID int    `json:"authorId" validate:"required,gt=0"`
	Title    string `json:"title" validate:"required,min=3"`
}

func (r *BlogResolver) Register(s *graphql.Schema) {
	graphql.Query(s, "author", func(_ *forest.Ctx, args GetAuthorArgs) (Author, error) {
		r.store.mu.RLock()
		defer r.store.mu.RUnlock()
		a, ok := r.store.authors[args.ID]
		if !ok {
			return Author{}, forest.NotFound("author %d not found", args.ID)
		}
		return a, nil
	}, graphql.WithDescription("Fetch a single author by ID"))

	graphql.Query(s, "authors", func(_ *forest.Ctx, _ graphql.NoArgs) ([]Author, error) {
		r.store.mu.RLock()
		defer r.store.mu.RUnlock()
		return []Author{r.store.authors[1], r.store.authors[2]}, nil
	})

	graphql.Mutation(s, "createArticle", func(_ *forest.Ctx, args CreateArticleArgs) (Article, error) {
		r.store.mu.Lock()
		defer r.store.mu.Unlock()
		art := Article{ID: len(r.store.articles) + 100, AuthorID: args.AuthorID, Title: args.Title}
		r.store.articles = append(r.store.articles, art)
		return art, nil
	},
		graphql.WithDescription("Create an article (requires admin JWT)"),
		graphql.WithGuards(auth.JWTGuard(r.jwt), auth.RolesGuard("admin")),
	)

	// NestJS @ResolveField() equivalent: Author.articles
	graphql.FieldResolver(s, "articles", func(_ *forest.Ctx, parent Author, _ graphql.NoArgs) ([]Article, error) {
		r.store.mu.RLock()
		defer r.store.mu.RUnlock()
		var out []Article
		for _, art := range r.store.articles {
			if art.AuthorID == parent.ID {
				out = append(out, art)
			}
		}
		return out, nil
	})
}

/* ───────────────────────── Tests ───────────────────────── */

func TestGraphQLQueriesFragmentsDirectivesGuardsIntrospectionAndPlayground(t *testing.T) {
	jwtCfg := auth.JWTConfig{Secret: "forest-graphql-test-secret-32bytes", Issuer: "forest", TTL: time.Hour}
	jwtSvc, err := auth.NewJWT(jwtCfg)
	if err != nil {
		t.Fatalf("NewJWT: %v", err)
	}
	adminTok, _ := jwtSvc.Sign(auth.Claims{Subject: "u1", Roles: []string{"admin"}})

	blogMod := forest.NewModule("blog").Providers(forest.Provider(NewAuthorStore))

	ta := foresttest.New(t, []*forest.Module{
		auth.Module(jwtCfg),
		blogMod,
		graphql.Module(graphql.ModuleOptions{
			Resolvers: []any{NewBlogResolver},
		}),
	}, forest.WithGlobalPrefix("/api"))

	// 1. Query with variable, alias, fragment, @include directive, and nested FieldResolver
	query := `
		fragment AuthorInfo on Author {
			__typename
			id
			name
		}
		query GetAuthor($id: Int!, $withArticles: Boolean!) {
			lead: author(id: $id) {
				...AuthorInfo
				articles @include(if: $withArticles) {
					id
					title
				}
			}
		}
	`
	var resp graphql.Response
	ta.Post("/graphql").JSON(graphql.Request{
		Query:         query,
		OperationName: "GetAuthor",
		Variables:     map[string]any{"id": 1, "withArticles": true},
	}).Do().ExpectStatus(http.StatusOK).DecodeJSON(&resp)

	if len(resp.Errors) > 0 {
		t.Fatalf("unexpected GraphQL errors: %+v", resp.Errors)
	}
	data := resp.Data.(map[string]any)
	lead := data["lead"].(map[string]any)
	if lead["__typename"] != "Author" || lead["name"] != "Paul Bunyan" {
		t.Fatalf("unexpected lead author: %+v", lead)
	}
	articles := lead["articles"].([]any)
	if len(articles) != 2 {
		t.Fatalf("expected 2 articles resolved via FieldResolver, got %d", len(articles))
	}

	// 2. Guarded Mutation fails without JWT -> structured UNAUTHORIZED error
	mut := `mutation { createArticle(authorId: 1, title: "Guarded Post") { id title } }`
	var unauthResp graphql.Response
	ta.Post("/graphql").JSON(graphql.Request{Query: mut}).Do().ExpectStatus(http.StatusOK).DecodeJSON(&unauthResp)
	if len(unauthResp.Errors) != 1 || unauthResp.Errors[0].Extensions["code"] != "UNAUTHORIZED" {
		t.Fatalf("expected UNAUTHORIZED GraphQL error, got %+v", unauthResp.Errors)
	}

	// 3. Guarded Mutation succeeds with Admin JWT
	var mutResp graphql.Response
	ta.Post("/graphql").Bearer(adminTok).JSON(graphql.Request{Query: mut}).Do().ExpectStatus(http.StatusOK).DecodeJSON(&mutResp)
	if len(mutResp.Errors) > 0 {
		t.Fatalf("expected guarded mutation to succeed, got errors: %+v", mutResp.Errors)
	}
	created := mutResp.Data.(map[string]any)["createArticle"].(map[string]any)
	if created["title"] != "Guarded Post" {
		t.Fatalf("unexpected created article: %+v", created)
	}

	// 4. Introspection (__schema)
	var introResp graphql.Response
	ta.Post("/graphql").JSON(graphql.Request{
		Query: `{ __schema { queryType { name } mutationType { name } types { name kind } } }`,
	}).Do().ExpectStatus(http.StatusOK).DecodeJSON(&introResp)
	if len(introResp.Errors) > 0 {
		t.Fatalf("introspection errors: %+v", introResp.Errors)
	}
	schemaObj := introResp.Data.(map[string]any)["__schema"].(map[string]any)
	if schemaObj["queryType"].(map[string]any)["name"] != "Query" {
		t.Fatalf("unexpected queryType: %+v", schemaObj)
	}

	// 5. SDL endpoint & Playground UI
	ta.Get("/graphql/sdl").Do().
		ExpectStatus(http.StatusOK).
		ExpectBodyContains("type Query").
		ExpectBodyContains("type Mutation").
		ExpectBodyContains("type Author").
		ExpectBodyContains("articles: [Article!]!")

	ta.Get("/graphql").Header("Accept", "text/html").Do().
		ExpectStatus(http.StatusOK).
		ExpectBodyContains("Forest GraphQL Playground")
}

func TestDataLoaderBatchesAndCachesConcurrentLoads(t *testing.T) {
	var batchCalls atomic.Int32
	dl := graphql.NewDataLoader(func(_ context.Context, keys []int) (map[int]string, error) {
		batchCalls.Add(1)
		out := make(map[int]string, len(keys))
		for _, k := range keys {
			out[k] = "user-" + string(rune('0'+k))
		}
		return out, nil
	}, graphql.WithBatchWindow(5*time.Millisecond))

	var wg sync.WaitGroup
	results := make([]string, 5)
	keys := []int{1, 2, 3, 2, 1}
	for i, k := range keys {
		wg.Add(1)
		go func(idx, key int) {
			defer wg.Done()
			v, err := dl.Load(context.Background(), key)
			if err != nil {
				t.Errorf("Load(%d): %v", key, err)
				return
			}
			results[idx] = v
		}(i, k)
	}
	wg.Wait()

	if batchCalls.Load() != 1 {
		t.Fatalf("expected 1 coalesced batch call, got %d", batchCalls.Load())
	}
	if results[0] != "user-1" || results[1] != "user-2" || results[2] != "user-3" {
		t.Fatalf("unexpected batch results: %v", results)
	}

	// Second Load hits per-loader cache without calling batchFn again
	v, err := dl.Load(context.Background(), 2)
	if err != nil || v != "user-2" || batchCalls.Load() != 1 {
		t.Fatalf("expected cached hit with batchCalls=1, got v=%q calls=%d err=%v", v, batchCalls.Load(), err)
	}
	_ = strings.TrimSpace(v)
}

func TestGraphQLSecurityGuardrailsDeprecationAndStrictHTTPStatus(t *testing.T) {
	var deprecatedHits []string

	schema := graphql.NewSchema()
	type Node struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}
	type ListArgs struct {
		Limit int `json:"limit"`
	}

	graphql.Query(schema, "node", func(_ *forest.Ctx, _ graphql.NoArgs) (Node, error) {
		return Node{ID: 1, Name: "root"}, nil
	}, graphql.WithDeprecated("use nodeV2 instead"))

	graphql.Query(schema, "heavyList", func(_ *forest.Ctx, _ ListArgs) ([]Node, error) {
		return []Node{{ID: 1, Name: "item"}}, nil
	}, graphql.WithComplexity(10))

	graphql.FieldResolver(schema, "child", func(_ *forest.Ctx, parent Node, _ graphql.NoArgs) (Node, error) {
		return Node{ID: parent.ID + 1, Name: "child"}, nil
	})

	sec := graphql.SecurityConfig{
		MaxDepth:             3,
		MaxComplexity:        50,
		MaxAliases:           2,
		DisableIntrospection: true,
		OnDeprecatedField: func(_ *forest.Ctx, typeName, fieldName, reason string) {
			deprecatedHits = append(deprecatedHits, typeName+"."+fieldName+":"+reason)
		},
	}

	ta := foresttest.New(t, []*forest.Module{
		graphql.Module(graphql.ModuleOptions{
			Schema:             schema,
			Security:           &sec,
			UseHTTPStatusCodes: true,
		}),
	})

	// 1. Depth bomb rejected with 400 + QUERY_DEPTH_EXCEEDED
	var resp graphql.Response
	ta.Post("/graphql").JSON(graphql.Request{
		Query: `{ node { child { child { child { id } } } } }`,
	}).Do().ExpectStatus(http.StatusBadRequest).DecodeJSON(&resp)
	if len(resp.Errors) != 1 || resp.Errors[0].Extensions["code"] != "QUERY_DEPTH_EXCEEDED" {
		t.Fatalf("expected QUERY_DEPTH_EXCEEDED, got %+v", resp.Errors)
	}

	// 2. Alias flooding rejected with 400 + MAX_ALIASES_EXCEEDED
	resp = graphql.Response{}
	ta.Post("/graphql").JSON(graphql.Request{
		Query: `{ a: node { id } b: node { id } c: node { id } }`,
	}).Do().ExpectStatus(http.StatusBadRequest).DecodeJSON(&resp)
	if len(resp.Errors) != 1 || resp.Errors[0].Extensions["code"] != "MAX_ALIASES_EXCEEDED" {
		t.Fatalf("expected MAX_ALIASES_EXCEEDED, got %+v", resp.Errors)
	}

	// 3. Complexity bomb (10 base + 100 * 2 = 210 > 50) rejected with 400
	resp = graphql.Response{}
	ta.Post("/graphql").JSON(graphql.Request{
		Query: `{ heavyList(limit: 100) { id name } }`,
	}).Do().ExpectStatus(http.StatusBadRequest).DecodeJSON(&resp)
	if len(resp.Errors) != 1 || resp.Errors[0].Extensions["code"] != "QUERY_COMPLEXITY_EXCEEDED" {
		t.Fatalf("expected QUERY_COMPLEXITY_EXCEEDED, got %+v", resp.Errors)
	}

	// 4. Production introspection disabled -> 403 INTROSPECTION_DISABLED
	resp = graphql.Response{}
	ta.Post("/graphql").JSON(graphql.Request{
		Query: `{ __schema { queryType { name } } }`,
	}).Do().ExpectStatus(http.StatusForbidden).DecodeJSON(&resp)
	if len(resp.Errors) != 1 || resp.Errors[0].Extensions["code"] != "INTROSPECTION_DISABLED" {
		t.Fatalf("expected INTROSPECTION_DISABLED, got %+v", resp.Errors)
	}

	// 5. Querying @deprecated field succeeds AND triggers OnDeprecatedField telemetry + SDL tag
	resp = graphql.Response{}
	ta.Post("/graphql").JSON(graphql.Request{Query: `{ node { id } }`}).Do().ExpectStatus(http.StatusOK).DecodeJSON(&resp)
	if len(deprecatedHits) != 1 || deprecatedHits[0] != "Query.node:use nodeV2 instead" {
		t.Fatalf("expected deprecation telemetry hit, got %v", deprecatedHits)
	}
	if !strings.Contains(schema.SDL(), `@deprecated(reason: "use nodeV2 instead")`) {
		t.Fatalf("expected @deprecated directive in SDL:\n%s", schema.SDL())
	}
}

func TestGraphQLAPQTrustedDocumentsCachingETagAndUseDataLoader(t *testing.T) {
	var resolverCalls atomic.Int32
	var loaderBatches atomic.Int32

	schema := graphql.NewSchema()
	type Book struct {
		ID       int    `json:"id"`
		AuthorID int    `json:"authorId"`
		Title    string `json:"title"`
	}

	graphql.Query(schema, "books", func(_ *forest.Ctx, _ graphql.NoArgs) ([]Book, error) {
		resolverCalls.Add(1)
		return []Book{
			{ID: 1, AuthorID: 10, Title: "Go Forest"},
			{ID: 2, AuthorID: 10, Title: "Lumberjack Patterns"},
		}, nil
	}, graphql.WithCacheControl(60*time.Second, graphql.CachePublic))

	// Zero-boilerplate request-scoped DataLoader via graphql.UseDataLoader!
	graphql.FieldResolver(schema, "authorName", func(ctx *forest.Ctx, parent Book, _ graphql.NoArgs) (string, error) {
		dl := graphql.UseDataLoader(ctx, "authors", func(_ context.Context, ids []int) (map[int]string, error) {
			loaderBatches.Add(1)
			out := make(map[int]string, len(ids))
			for _, id := range ids {
				out[id] = "Paul"
			}
			return out, nil
		})
		return dl.Load(ctx.Context(), parent.AuthorID)
	})

	q := `{ books { id title authorName } }`
	qHash := graphql.HashQuery(q)

	ta := foresttest.New(t, []*forest.Module{
		cache.Module(cache.NewMemory()),
		graphql.Module(graphql.ModuleOptions{
			Schema:           schema,
			PersistedQueries: graphql.PersistedQueryConfig{Enabled: true},
		}),
	})

	// 1. APQ miss -> PERSISTED_QUERY_NOT_FOUND
	var missResp graphql.Response
	ta.Post("/graphql").JSON(graphql.Request{
		Extensions: map[string]any{"persistedQuery": map[string]any{"version": 1, "sha256Hash": qHash}},
	}).Do().ExpectStatus(http.StatusOK).DecodeJSON(&missResp)
	if len(missResp.Errors) != 1 || missResp.Errors[0].Extensions["code"] != "PERSISTED_QUERY_NOT_FOUND" {
		t.Fatalf("expected PERSISTED_QUERY_NOT_FOUND, got %+v", missResp.Errors)
	}

	// 2. APQ register + execute -> Cache MISS, sets Cache-Control + ETag, UseDataLoader deduplicates author lookup!
	res1 := ta.Post("/graphql").JSON(graphql.Request{
		Query:      q,
		Extensions: map[string]any{"persistedQuery": map[string]any{"version": 1, "sha256Hash": qHash}},
	}).Do().
		ExpectStatus(http.StatusOK).
		ExpectHeader("X-GraphQL-Cache", "MISS").
		ExpectHeader("Cache-Control", "public, max-age=60")
	etag := res1.Rec.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("expected ETag header on cacheable GraphQL query")
	}
	if resolverCalls.Load() != 1 || loaderBatches.Load() != 1 {
		t.Fatalf("expected 1 resolver call and 1 DataLoader batch, got resolver=%d batches=%d", resolverCalls.Load(), loaderBatches.Load())
	}

	// 3. Subsequent APQ hash-only call -> Cache HIT (zero resolver execution!)
	ta.Post("/graphql").JSON(graphql.Request{
		Extensions: map[string]any{"persistedQuery": map[string]any{"version": 1, "sha256Hash": qHash}},
	}).Do().
		ExpectStatus(http.StatusOK).
		ExpectHeader("X-GraphQL-Cache", "HIT").
		ExpectBodyContains("Go Forest")
	if resolverCalls.Load() != 1 {
		t.Fatalf("expected cached response without re-running resolver, got %d calls", resolverCalls.Load())
	}

	// 4. Conditional GET/POST with matching If-None-Match -> 304 Not Modified
	ta.Post("/graphql").Header("If-None-Match", etag).JSON(graphql.Request{
		Extensions: map[string]any{"persistedQuery": map[string]any{"version": 1, "sha256Hash": qHash}},
	}).Do().ExpectStatus(http.StatusNotModified)

	// 5. Trusted Documents strict allow-list rejects unknown ad-hoc query with 403
	strictApp := foresttest.New(t, []*forest.Module{
		graphql.Module(graphql.ModuleOptions{
			Schema:             schema,
			UseHTTPStatusCodes: true,
			PersistedQueries: graphql.PersistedQueryConfig{
				TrustedOnly:      true,
				TrustedDocuments: map[string]string{qHash: q},
			},
		}),
	})
	strictApp.Post("/graphql").JSON(graphql.Request{Query: `{ books { id } }`}).Do().
		ExpectStatus(http.StatusForbidden).
		ExpectBodyContains("PERSISTED_QUERY_NOT_ALLOWED")
	strictApp.Post("/graphql").JSON(graphql.Request{
		Extensions: map[string]any{"persistedQuery": map[string]any{"version": 1, "sha256Hash": qHash}},
	}).Do().ExpectStatus(http.StatusOK).ExpectBodyContains("Go Forest")
}
