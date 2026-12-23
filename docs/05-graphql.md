# GraphQL & DataLoader

Forest's `github.com/nuulabhq/goforest/graphql` package is a **100% pure-Go, code-first GraphQL engine** with zero SDL codegen. Define Go structs and generic resolvers, and Forest automatically infers the GraphQL schema, serves `/graphql` (HTTP, `graphql-ws` WebSockets, and `graphql-sse`), exposes `/graphql/sdl`, and mounts an interactive GraphQL Playground UI.

---

## Setup with `graphql.Module`

Register `graphql.Module` in your Forest app and pass NestJS-style `Resolver` constructors — their dependencies (ORM repositories, services, caches) are auto-wired from Forest's DI container:

```go
type CatalogResolver struct {
	books *orm.Repository[Book]
	authors *orm.Repository[Author]
}

func NewCatalogResolver(books *orm.Repository[Book], authors *orm.Repository[Author]) *CatalogResolver {
	return &CatalogResolver{books: books, authors: authors}
}

func (r *CatalogResolver) Register(s *graphql.Schema) {
	// Register Queries, Mutations, Subscriptions, FieldResolvers, Scalars, etc.
}

app := forest.New([]*forest.Module{
	cache.Module(nil),
	orm.Module(orm.ModuleOptions{Engine: engine}),
	booksModule,
	graphql.Module(graphql.ModuleOptions{
		Path:               "/graphql",
		Resolvers:          []any{NewCatalogResolver},
		Plugins:            []graphql.Plugin{graphql.TimingPlugin{}},
		UseHTTPStatusCodes: true,
		Security: &graphql.SecurityConfig{
			MaxDepth:      8,
			MaxComplexity: 300,
			MaxAliases:    10,
		},
	}),
})
```

> **Note:** `graphql.Module` calls `.SkipGlobalPrefix()` automatically so `/graphql` and `/graphql/sdl` stay at the root path even when `forest.WithGlobalPrefix("/api")` is configured.

---

## Queries, Mutations & Subscriptions

All GraphQL operations use generic type-safe signatures with automatic argument binding and `forest.Validate` validation. Use `graphql.NoArgs` when a field takes no arguments.

### Queries & Mutations

```go
type BookArgs struct {
	ID int64 `json:"id" validate:"required,gt=0"`
}

type CreateBookArgs struct {
	Title    string `json:"title" validate:"required,min=2"`
	AuthorID int64  `json:"author_id" validate:"required,gt=0"`
}

func (r *CatalogResolver) Register(s *graphql.Schema) {
	graphql.Query(s, "books", func(ctx *forest.Ctx, _ graphql.NoArgs) ([]Book, error) {
		return r.books.FindAll(ctx.Context())
	},
		graphql.WithDescription("List all books"),
		graphql.WithCacheControl(30*time.Second, graphql.CachePublic),
	)

	graphql.Query(s, "book", func(ctx *forest.Ctx, args BookArgs) (*Book, error) {
		return r.books.FindByID(ctx.Context(), args.ID)
	})

	graphql.Mutation(s, "createBook", func(ctx *forest.Ctx, args CreateBookArgs) (*Book, error) {
		book := Book{Title: args.Title, AuthorID: args.AuthorID}
		if err := r.books.Create(ctx.Context(), &book); err != nil {
			return nil, err
		}
		return &book, nil
	},
		graphql.WithGuards(auth.AuthGuard("jwt"), auth.RolesGuard("editor", "admin")),
		graphql.WithComplexity(5),
	)
}
```

### Real-Time Subscriptions (`graphql-ws` & `graphql-sse`)

Return a typed `<-chan Evt` from `graphql.Subscription`. Forest automatically projects every emitted event through the client's selection set (supporting aliases, fragments, directives, and nested `FieldResolver`s) and serves both:

- **WebSocket (`graphql-ws` protocol)**: `GET /graphql` with `Upgrade: websocket`
- **Server-Sent Events (`graphql-sse`)**: `POST` or `GET /graphql` with `Accept: text/event-stream` (or a `subscription { ... }` document)

```go
type BookEventsArgs struct {
	AuthorID int64 `json:"author_id"`
}

graphql.Subscription(s, "bookPublished", func(ctx *forest.Ctx, args BookEventsArgs) (<-chan Book, error) {
	ch := make(chan Book, 16)
	unsubscribe := eventBus.Subscribe(args.AuthorID, ch)
	go func() {
		<-ctx.Context().Done()
		unsubscribe()
		close(ch)
	}()
	return ch, nil
}, graphql.WithGuards(auth.AuthGuard("jwt")))
```

---

## `FieldResolver` & Concurrent `UseDataLoader`

Attach nested or computed fields onto any Go struct type with `graphql.FieldResolver[Parent, Args, Res]`. To eliminate N+1 queries across list fields, call `graphql.UseDataLoader` inside the field resolver — Forest lazily stores one request-scoped `DataLoader` in `*forest.Ctx` (via `forest.GetOrSet`) and coalesces concurrent `Load` calls into a single batched query:

```go
graphql.FieldResolver(s, "author", func(ctx *forest.Ctx, book Book, _ graphql.NoArgs) (Author, error) {
	loader := graphql.UseDataLoader(ctx, "authors_by_id", func(bgCtx context.Context, ids []int64) (map[int64]Author, error) {
		rows, err := r.authors.Query().Filter(AuthorID.In(ids...)).All(bgCtx)
		if err != nil {
			return nil, err
		}
		byID := make(map[int64]Author, len(rows))
		for _, a := range rows {
			byID[a.ID] = a
		}
		return byID, nil
	},
		graphql.WithBatchWindow(graphql.DefaultDataLoaderWait), // default 200µs; 0 = immediate
		graphql.WithMaxBatch(100),
	)
	return loader.Load(ctx.Context(), book.AuthorID)
})
```

### DataLoader Tuning & Helpers

| Option / Method | Description |
| --- | --- |
| `graphql.DefaultDataLoaderWait` | Package-level default batching window (`200 * time.Microsecond`) |
| `graphql.WithBatchWindow(d)` | Custom coalescing window; pass `0` for immediate dispatch with per-request memoization |
| `graphql.WithMaxBatch(n)` | Dispatches immediately once `n` keys are queued (default `100`) |
| `loader.Prime(key, val)` | Pre-populates the request cache for `key` |
| `loader.Clear(key)` | Evicts a single key from the request cache |

---

## Rich Type System: Scalars, Enums, Interfaces & Unions

### Custom Scalars

```go
type DateOnly time.Time

graphql.RegisterScalar(s, graphql.ScalarConfig[DateOnly]{
	Name:        "Date",
	Description: "ISO-8601 calendar date (YYYY-MM-DD)",
	Serialize: func(d DateOnly) (any, error) {
		return time.Time(d).Format("2006-01-02"), nil
	},
	ParseValue: func(raw any) (DateOnly, error) {
		t, err := time.Parse("2006-01-02", fmt.Sprint(raw))
		return DateOnly(t), err
	},
})
```

### Enums

```go
type BookStatus string

const (
	StatusDraft     BookStatus = "DRAFT"
	StatusPublished BookStatus = "PUBLISHED"
)

// Binds Go type BookStatus to GraphQL enum BookStatus with automatic arg validation:
graphql.RegisterEnumType(s, "BookStatus", []BookStatus{StatusDraft, StatusPublished}, "Publication status")
```

### Interfaces & Unions

```go
// Interface: emitted as `interface Node` and `type Book implements Node`
graphql.RegisterInterface(s, "Node", []graphql.InterfaceField{
	{Name: "id", Type: "ID!"},
}, Book{}, Author{})

// Union: works seamlessly with `... on Book { title } ... on Author { name }`
graphql.RegisterUnion(s, "SearchResult", Book{}, Author{})
```

---

## Custom Directives, Field Middleware & Plugins

### Custom Directives

```go
s.RegisterDirective("upper", func(_ *forest.Ctx, _ map[string]any, next func() (any, error)) (any, error) {
	val, err := next()
	if err != nil {
		return nil, err
	}
	if str, ok := val.(string); ok {
		return strings.ToUpper(str), nil
	}
	return val, nil
})
```

Clients can then execute `{ book(id: 1) { title @upper } }`.

### Field Middleware

Apply field middleware globally (`s.UseFieldMiddleware` / `ModuleOptions.FieldMiddleware`) or per field (`graphql.WithFieldMiddleware`):

```go
auditField := func(ctx *forest.Ctx, info graphql.FieldInfo, next func() (any, error)) (any, error) {
	start := time.Now()
	val, err := next()
	slog.Debug("gql field", "parent", info.ParentType, "field", info.FieldName, "ms", time.Since(start).Milliseconds())
	return val, err
}

s.UseFieldMiddleware(auditField)
```

### Lifecycle Plugins & `TimingPlugin`

Embed `graphql.BasePlugin` to hook into `OnRequest`, `OnParse`, `OnValidate`, `OnExecute`, `OnError`, and `WillSendResponse`. Forest includes `graphql.TimingPlugin{}` out of the box, which adds `extensions.timing.duration_ms` to every response:

```go
type AuditPlugin struct {
	graphql.BasePlugin
}

func (AuditPlugin) OnError(ctx *forest.Ctx, errs []*graphql.Error) {
	slog.Warn("graphql errors", "count", len(errs), "request_id", ctx.RequestID())
}

s.UsePlugins(graphql.TimingPlugin{}, AuditPlugin{})
```

---

## Apollo Federation v2 Subgraph

Turn any Forest GraphQL schema into an **Apollo Federation v2 Subgraph** by setting `Federation: true` (or calling `s.EnableFederation()`) and registering `@key` reference resolvers with `graphql.EntityResolver[Ref, Entity]`:

```go
type UserRef struct {
	ID int64 `json:"id"`
}

// Registers @key(fields: "id") and wires `_service { sdl }` + `_entities(representations: [...])`:
graphql.EntityResolver(s, "id", func(ctx *forest.Ctx, ref UserRef) (User, error) {
	u, err := userRepo.FindByID(ctx.Context(), ref.ID)
	if err != nil {
		return User{}, err
	}
	return *u, nil
})
```

`_service { sdl }` automatically emits `s.FederatedSDL()` including `extend schema @link(url: "https://specs.apollo.dev/federation/v2.0", import: ["@key"])` and `scalar _Any`.

---

## Production Security, APQ & Trusted Documents

### Security Guardrails

Forest applies `graphql.DefaultSecurityConfig()` automatically (`MaxDepth: 10`, `MaxComplexity: 500`, `MaxAliases: 15`). Tighten it for production:

```go
Security: &graphql.SecurityConfig{
	MaxDepth:             8,
	MaxComplexity:        250,
	MaxAliases:           10,
	DisableIntrospection: true, // blocks __schema and __type
	OnDeprecatedField: func(ctx *forest.Ctx, typeName, fieldName, reason string) {
		slog.Warn("deprecated GraphQL field queried", "type", typeName, "field", fieldName, "reason", reason)
	},
},
```

Complexity automatically accounts for list multipliers (`limit`, `first`, `last`, `take`, `perPage`, `per_page`) and per-field `graphql.WithComplexity(cost)`.

### APQ & Strict Trusted Documents

Enable Apollo **Automatic Persisted Queries (APQ)** or lock production down to an explicit SHA-256 allow-list (**Trusted Documents**):

```go
q := `{ books { id title } }`

graphql.Module(graphql.ModuleOptions{
	Resolvers: []any{NewCatalogResolver},
	PersistedQueries: graphql.PersistedQueryConfig{
		Enabled:     true,
		TrustedOnly: true, // rejects any ad-hoc query not in TrustedDocuments
		TrustedDocuments: map[string]string{
			graphql.HashQuery(q): q,
		},
	},
})
```

---

## Response Caching, `ETag` & Playground UI

Annotate read queries with `graphql.WithCacheControl(maxAge, scope)` (`graphql.CachePublic` or `graphql.CachePrivate`). When a `cache.Store` is configured on `ModuleOptions.CacheStore` (or registered globally via `cache.Module`), Forest automatically:

1. Caches the serialized JSON response (scoped per bearer token for `CachePrivate`).
2. Sets `Cache-Control`, `X-GraphQL-Cache: HIT|MISS`, and weak `ETag` headers.
3. Short-circuits matching `If-None-Match` requests with `304 Not Modified`.

### Playground UI & SDL

Visiting `GET /graphql` in a browser opens the built-in zero-dependency **Forest GraphQL Playground** (`⌘/Ctrl + Enter` to execute, JSON variables editor, and one-click link to `/graphql/sdl`). Disable in production by setting `Playground: ptr(false)` and `ExposeSDL: ptr(false)` in `ModuleOptions`.
