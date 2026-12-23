# ORM, Migrations & Caching

Forest ships with two tightly integrated data packages:

- **`github.com/nuulabhq/goforest/orm`** — a pure-Go, generic ORM combining NestJS/TypeORM repository injection, Drizzle-style compile-time `Col[T]` expressions, Prisma-inspired `Omit`/cursor pagination/`DataContract`/RLS/guardrails, and Laravel-style scopes and model factories.
- **`github.com/nuulabhq/goforest/cache`** — bounded LRU in-memory caching, Redis distributed caching, L1+L2 tiered caching, singleflight stampede protection, cache tags, and HTTP `CacheInterceptor`.

---

## Defining Models

Embed `orm.Model` (ID + `CreatedAt`/`UpdatedAt`) or `orm.SoftDeleteModel` (adds indexed `DeletedAt *time.Time`) and configure columns, real SQL foreign keys, JSON columns, optimistic locking, and relations with `orm:"..."` tags:

```go
package models

import (
	"time"

	"github.com/nuulabhq/goforest/orm"
)

type User struct {
	orm.SoftDeleteModel
	Email        string         `orm:"unique,notNull,index" json:"email"`
	Name         string         `orm:"notNull" json:"name"`
	PasswordHash string         `orm:"notNull" json:"-"`
	Role         string         `orm:"notNull,default:'member'" json:"role"`
	Settings     map[string]any `orm:"json" json:"settings"`
	Version      int            `orm:"version" json:"version"` // optimistic locking

	// Relations
	Posts   []Post   `orm:"hasMany,foreignKey:author_id" json:"posts,omitempty"`
	Profile *Profile `orm:"hasOne,foreignKey:user_id" json:"profile,omitempty"`
}

type Post struct {
	orm.Model
	// Real SQL FOREIGN KEY constraint emitted in DDL:
	AuthorID int64  `orm:"notNull,index,fk:users(id),onDelete:cascade" json:"author_id"`
	Title    string `orm:"notNull" json:"title"`
	Body     string `orm:"notNull" json:"body"`
	Status   string `orm:"notNull,default:'draft',index" json:"status"`

	Author *User `orm:"belongsTo,foreignKey:author_id" json:"author,omitempty"`
	Tags   []Tag `orm:"manyToMany,joinTable:post_tags,foreignKey:post_id,joinKey:tag_id" json:"tags,omitempty"`
}

type Tag struct {
	orm.Model
	Name string `orm:"unique,notNull" json:"name"`
}
```

Implement `orm.TableNamer` (`TableName() string`) on any model to customize its SQL table name (defaults to pluralized `snake_case`).

---

## Dialects & Engine Setup

Forest ORM supports **PostgreSQL**, **SQLite**, and **MySQL** via dialect implementations:

| Dialect | Constructor | Placeholders | `RETURNING` |
| --- | --- | --- | --- |
| `orm.PostgresDialect{}` | `orm.NewPGX(database)` / `orm.NewPGXPool(pool)` / `orm.NewSQL(sqlDB, orm.PostgresDialect{})` | `$1, $2` | Yes |
| `orm.SQLiteDialect{}` | `orm.NewSQL(sqlDB, orm.SQLiteDialect{})` | `?` | Yes (SQLite 3.35+) |
| `orm.MySQLDialect{}` | `orm.NewSQL(sqlDB, orm.MySQLDialect{})` | `?` | No (`LastInsertId`) |

### `orm.Module` & `orm.ForFeature[T]`

Register the ORM globally with `orm.Module` and inject `*orm.Repository[T]` into feature modules with `orm.ForFeature[T]()`:

```go
engine := orm.NewSQL(sqlDB, orm.PostgresDialect{},
	orm.WithLogger(app.Logger()),
	orm.WithSlowQueryThreshold(150*time.Millisecond),
	orm.WithCacheStore(cacheStore),
)

usersModule := forest.NewModule("users").
	Providers(
		orm.ForFeature[User](),
		forest.Provider(NewUsersService), // func(repo *orm.Repository[User]) *UsersService
	).
	Controllers(NewUsersController)

app := forest.New([]*forest.Module{
	orm.Module(orm.ModuleOptions{
		Engine:      engine,
		Models:      []any{User{}, Post{}, Tag{}},
		AutoMigrate: true, // dev convenience; use Migrator in production
	}),
	usersModule,
})
```

If `ModuleOptions.Engine` is `nil`, `orm.Module()` automatically resolves `*db.DB` from Forest's DI container and wraps it with `PostgresDialect`.

---

## Type-Safe Queries (`Col[T]`), `Omit` & Pagination

Define typed column handles with `orm.Column[T]` (Drizzle style) to write refactor-safe, dialect-portable filters:

```go
var (
	UserEmail  = orm.Column[string]("email")
	UserRole   = orm.Column[string]("role")
	UserAge    = orm.Column[int]("age")
	PostStatus = orm.Column[string]("status")
	PostViews  = orm.Column[int]("views")
)

users, err := userRepo.Query().
	Omit("password_hash").
	Filter(orm.And(
		UserEmail.ILike("%@forest.dev"),
		orm.Or(UserRole.In("admin", "editor"), UserAge.Between(21, 65)),
	)).
	OrderByExpr(UserEmail.Asc()).
	Limit(50).
	All(ctx)
```

Supported `Col[T]` predicates include `Eq`, `Neq`, `Gt`, `Gte`, `Lt`, `Lte`, `Like`, `ILike` (native `ILIKE` on Postgres, `LOWER() LIKE LOWER()` elsewhere), `Between`, `In`, `NotIn`, `IsNull`, `IsNotNull`, combined with `orm.And`, `orm.Or`, `orm.Not`, and `orm.RawExpr`.

### Offset & Cursor Pagination

```go
// Offset pagination (returns *orm.Page[Post] with Total, TotalPages, HasNext, HasPrev):
page, err := postRepo.Query().
	Filter(PostStatus.Eq("published")).
	OrderBy("id", orm.Desc).
	Paginate(ctx, 1, 20)

// Keyset / cursor pagination (O(1) on large tables; returns *orm.CursorPage[Post]):
cursorPage, err := postRepo.Query().
	CursorPaginate(ctx, "id", lastSeenID, 25)
// Next request passes cursorPage.NextCursor
```

---

## Relations & Scoped `Preload` / `PreloadWith`

Forest eager-loads `HasMany`, `HasOne`, `BelongsTo`, and `ManyToMany` relations using batched `WHERE fk IN (...)` queries (zero N+1 queries):

```go
// Basic preload (supports dot paths for nested relations):
users, err := userRepo.Query().
	Preload("Profile", "Posts.Tags").
	All(ctx)

// Scoped preload: select/omit columns, filter, sort, and limit relation rows:
users, err = userRepo.Query().
	PreloadWith("Posts",
		orm.PreloadSelect("id", "author_id", "title", "status"),
		orm.PreloadOmit("body"),
		orm.PreloadFilter(PostStatus.Eq("published")),
		orm.PreloadOrderBy("id", orm.Desc),
		orm.PreloadLimit(10),
	).
	All(ctx)
```

---

## Streaming (`iter.Seq2`), Scopes & Factories

### Streaming Large Result Sets

Use Go 1.23+ `iter.Seq2` iterators via `Stream` and `StreamBatches` to process millions of rows without buffering them in memory:

```go
for post, err := range postRepo.Query().Filter(PostStatus.Eq("published")).Stream(ctx) {
	if err != nil {
		return err
	}
	if err := indexPost(ctx, post); err != nil {
		return err
	}
}

for batch, err := range postRepo.Query().StreamBatches(ctx, 500) {
	if err != nil {
		return err
	}
	processBatch(batch)
}
```

### Reusable `Scope[T]` & `WithScopes`

```go
func Published() orm.Scope[Post] {
	return func(q *orm.QueryBuilder[Post]) *orm.QueryBuilder[Post] {
		return q.Filter(PostStatus.Eq("published"))
	}
}

func ForAuthor(authorID int64) orm.Scope[Post] {
	return func(q *orm.QueryBuilder[Post]) *orm.QueryBuilder[Post] {
		return q.WhereEq("author_id", authorID)
	}
}

// Derive a scoped repository (applies Published() to every Query()):
publishedPosts := postRepo.WithScopes(Published())
mine, err := publishedPosts.Scoped(ForAuthor(42)).All(ctx)
```

### Model `Factory[T]` for Seeds & Tests

```go
userFactory := orm.NewFactory(userRepo, func(seq int) User {
	return User{
		Email: fmt.Sprintf("user%d@forest.dev", seq),
		Name:  fmt.Sprintf("User %d", seq),
		Role:  "member",
	}
})

// In-memory only:
draft := userFactory.Make(func(u *User) { u.Name = "Custom" })

// Persisted with composable states:
admins, err := userFactory.
	State(func(u *User) { u.Role = "admin" }).
	CreateMany(ctx, 5)
```

---

## Runtime Guardrails (`BudgetMiddleware` & `LintMiddleware`)

Attach Prisma-8-style runtime query budgets and SQL safety linters via `engine.Use(...)`:

```go
engine.Use(
	orm.BudgetMiddleware(orm.BudgetConfig{
		MaxDuration:          250 * time.Millisecond,
		CancelOnTimeout:      true,
		MaxQueriesPerContext: 15, // catches N+1 query explosions per request
		Strict:               true,
	}),
	orm.LintMiddleware(orm.LintConfig{
		DisallowUnboundedSelect: true, // flags SELECT without LIMIT
		DisallowUnscopedWrite:   true, // blocks UPDATE/DELETE without WHERE
		DisallowSelectStar:      true,
		Strict:                  true,
	}),
)

// Track per-request query counts in a middleware or test:
reqCtx, tracker := orm.WithQueryBudget(ctx)
```

Violations return `*orm.GuardrailError` matching `errors.Is(err, orm.ErrBudgetExceeded)` or `errors.Is(err, orm.ErrLintViolation)`.

---

## Native `pgvector` Embeddings

Store and search embeddings natively on PostgreSQL with `orm.Vector` (`[]float32`), `orm:"vector:1536"`, `orm.VectorColumn`, and `orm.VectorIndexDDL`:

```go
type Document struct {
	orm.Model
	Title     string     `orm:"notNull" json:"title"`
	Embedding orm.Vector `orm:"vector:1536" json:"embedding"`
}

var DocEmbedding = orm.VectorColumn("embedding")

// Nearest-neighbor cosine search:
matches, err := docRepo.Query().
	Filter(DocEmbedding.CosineDistanceLt(queryVec, 0.35)).
	OrderByExpr(DocEmbedding.OrderByCosine(queryVec)).
	Limit(10).
	All(ctx)

// Generate HNSW or IVFFlat index DDL:
ddl := orm.VectorIndexDDL(orm.PostgresDialect{}, "documents", "embedding", orm.VectorIndexOptions{
	Method:         orm.VectorIndexHNSW, // or orm.VectorIndexIVFFlat
	OpClass:        orm.VectorOpsCosine, // or VectorOpsL2, VectorOpsIP
	M:              16,
	EfConstruction: 64,
})
```

---

## `DataContract` & Live Schema Verification

Export a deterministic, SHA-256-hashed `contract.json` from your Go models and verify live databases in CI or at startup before traffic hits:

```go
// Export hashed contract artifact:
contract, err := engine.ExportContractJSON("./schema/contract.json", User{}, Post{})

// Load & verify contract integrity and live DB columns:
raw, _ := os.ReadFile("./schema/contract.json")
loaded, err := orm.ParseContractJSON(raw)
report, err := engine.VerifyContract(ctx, loaded)
if err := report.Err(); err != nil {
	log.Fatalf("database drift detected: %v", err)
}
```

---

## PostgreSQL Row-Level Security (`RLSPolicy` & `WithRLS`)

Declare PostgreSQL RLS policies directly on models by implementing `orm.RLSProvider` (`RLSPolicies() []orm.RLSPolicy`), and execute tenant-isolated transactions via `engine.WithRLS`:

```go
type TenantDoc struct {
	orm.Model
	TenantID string `orm:"notNull,index" json:"tenant_id"`
	Title    string `orm:"notNull" json:"title"`
}

func (TenantDoc) RLSPolicies() []orm.RLSPolicy {
	return []orm.RLSPolicy{{
		Name:      "tenant_isolation",
		Command:   orm.RLSAll,
		Using:     "tenant_id = current_setting('app.tenant_id', true)",
		WithCheck: "tenant_id = current_setting('app.tenant_id', true)",
	}}
}

// Uses parameterized SELECT set_config($1, $2, true) inside a transaction:
err := engine.WithRLS(ctx, map[string]string{"app.tenant_id": tenantID}, func(txCtx context.Context) error {
	docs, err := docRepo.FindAll(txCtx)
	return err
})
```

---

## Read Replicas & Multi-Database Connections

### Read/Write Replica Splitting

Non-transactional reads round-robin across replicas while all writes and active `Transaction` blocks automatically route to the primary:

```go
engine := orm.NewSQL(primarySQL, orm.PostgresDialect{},
	orm.WithReadReplicas(replica1Exec, replica2Exec),
)
```

### Multi-Database `ConnectionsModule`

```go
app := forest.New([]*forest.Module{
	orm.ConnectionsModule(map[string]*orm.Engine{
		"primary":   primaryEngine,
		"analytics": analyticsEngine,
	}),
	forest.NewModule("reports").Providers(
		orm.ForFeatureNamed[EventMetric]("analytics"),
		forest.Provider(NewReportsService),
	),
})
```

---

## Transactional `Migrator` & Drift Detection

Use `orm.NewMigrator` for safe, reversible, checksum-verified production migrations (tracked in `forest_orm_migrations`):

```go
migrator := orm.NewMigrator(engine,
	orm.Migration{
		Version: "20261223_001",
		Name:    "create_users",
		Up:      []string{`CREATE TABLE users (id BIGSERIAL PRIMARY KEY, email TEXT UNIQUE NOT NULL)`},
		Down:    []string{`DROP TABLE IF EXISTS users`},
	},
)

// Preview pending SQL without executing:
pendingSQL, err := migrator.DryRun(ctx)

// Apply all pending migrations transactionally (returns ErrMigrationDrift if history was altered):
applied, err := migrator.Up(ctx)

// Check status ("applied" | "pending" | "drifted"):
statuses, err := migrator.Status(ctx)

// Roll back the last N migrations:
rolledBack, err := migrator.Rollback(ctx, 1)
```

---

## Caching (`cache/`)

Forest's `cache` package provides a unified `cache.Store` interface with bounded LRU memory, Redis, and L1+L2 tiered backends.

### Stores & Tiered Setup

```go
// 1. Bounded LRU in-memory store (with Stats() telemetry)
mem := cache.NewMemory(cache.MemoryConfig{
	MaxEntries: 10_000,
	DefaultTTL: 5 * time.Minute,
})

// 2. Distributed Redis store
rdb := cache.NewRedis(cache.RedisConfig{
	Address:    "localhost:6379",
	Prefix:     "myapp:cache:",
	DefaultTTL: 10 * time.Minute,
})

// 3. L1 (Memory) + L2 (Redis) TieredStore (auto-backfills L1 on L2 hits)
tiered := cache.NewTiered(mem, rdb, 30*time.Second)

// Register globally in Forest DI:
app := forest.New([]*forest.Module{
	cache.Module(tiered),
})
```

### Stampede-Protected `Remember[T]`, Tags & Namespaces

`cache.Remember[T]` uses built-in **singleflight coalescing** so concurrent cache misses on the same hot key execute the loader only once:

```go
user, err := cache.Remember(ctx, store, "user:42", 5*time.Minute, func(ctx context.Context) (User, error) {
	return userRepo.FindByID(ctx, 42)
})

// Tag-based group invalidation:
profile, err := cache.RememberWithTags(ctx, store, "profile:42", 5*time.Minute, []string{"users", "user:42"}, loader)
_ = store.(cache.Tagger).InvalidateTag(ctx, "user:42")

// Tenant-isolated namespace wrapper:
tenantCache := cache.WithNamespace(store, "tenant:acme")
```

### HTTP `CacheInterceptor` & ORM Query Caching

```go
// Cache HTTP GET responses (adds X-Cache: HIT/MISS headers):
r.GET("/catalog", forest.HandleNoBody(c.ListCatalog)).
	Interceptors(cache.InterceptorWithOptions(cache.InterceptorOptions{
		Store: store,
		TTL:   2 * time.Minute,
		Tags:  []string{"catalog"},
		SkipFunc: func(ctx *forest.Ctx) bool {
			return ctx.Query("fresh") == "1"
		},
	}))

// Cache individual ORM queries using the Engine's WithCacheStore:
featured, err := postRepo.Query().
	Filter(PostStatus.Eq("published")).
	Cache(time.Minute, "featured_posts").
	All(ctx)
```
