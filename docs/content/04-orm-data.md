# ORM, Migrations & Caching

Map Go structs to SQL tables, perform application writes through typed repositories and build read queries that return just the fields a feature needs.

Use this overview to build a publishing service. Each chapter below goes deeper into one operation, with standalone application code and concrete failure cases. The [SQL playground](/playground?tab=orm) shows the statements Forest generates without opening a connection.

| Task | Start here |
| --- | --- |
| Connect and model a table | [Connection setup](/docs/databases-datalakes-nosql/connections), [PostgreSQL pools](/docs/databases-datalakes-nosql/postgres-pools), [models and queries](/docs/orm-data/models-and-queries), [repository injection](/docs/orm-data/repository-injection) |
| Change records | [CRUD](/docs/orm-data/crud), [batch inserts and upserts](/docs/orm-data/batch-upsert), [soft deletes](/docs/orm-data/soft-deletes), [hooks](/docs/orm-data/lifecycle-hooks) |
| Build a read API | [Pagination](/docs/orm-data/pagination), [relations](/docs/orm-data/relations), [joins](/docs/orm-data/joins), [aggregates](/docs/orm-data/aggregates), [raw SQL and plans](/docs/orm-data/raw-sql) |
| Handle concurrent writes | [Transactions](/docs/orm-data/transactions), [version checks](/docs/orm-data/optimistic-locking), [row locks](/docs/orm-data/row-locking) |
| Operate a service | [Migrations](/docs/orm-data/migrations), [query budgets](/docs/orm-data/query-guardrails), [caching](/docs/orm-data/query-caching) |
| Use PostgreSQL features | [Row-level security](/docs/orm-data/row-security), [vector search](/docs/orm-data/vector-search) |

---

## Defining Models

[Map a trail table and inspect the generated SQL](/docs/orm-data/models-and-queries).

The publishing service needs users, profiles, posts and tags. A user can be archived while posts retain their author ID. Embed `orm.SoftDeleteModel` on users and `orm.Model` on records that only need an auto-generated ID and timestamps. The example assumes a reviewed migration has created the tables and the `post_tags(post_id, tag_id)` join table.

```go
package example

import (
	"context"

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

type Profile struct {
	orm.Model
	UserID    int64 `orm:"unique,notNull,fk:users(id),onDelete:cascade"`
	Biography string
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

func Publish(ctx context.Context, engine *orm.Engine, authorID int64, title, body string) (*Post, error) {
	post := Post{AuthorID: authorID, Title: title, Body: body, Status: "published"}
	err := engine.Transaction(ctx, func(tx context.Context) error {
		_, err := orm.Query[User](engine).WhereEq("id", authorID).ForUpdate().First(tx)
		if err != nil {
			return err
		}
		return orm.NewRepository[Post](engine).Create(tx, &post)
	})
	if err != nil {
		return nil, err
	}
	return &post, nil
}
```

Call `Publish` with an authorized author ID and validated input on a PostgreSQL engine. The locking read returns `orm.ErrNotFound` for an archived user. The new post is returned with its generated ID after commit. A foreign key alone would accept an archived author because the user row still exists.

Implement [TableNamer](/reference/orm#TableNamer) to customize the default pluralized snake-case table name. Tags such as `default:'draft'` affect generated DDL. An ordinary empty string is still a value on insert, so set the initial status explicitly in application code.

---

## Dialects & Engine Setup

Compare the constructors, parameter placeholders, and `RETURNING` support for three common SQL dialects below. The [full dialect guide](/docs/databases-datalakes-nosql) covers all 21 dialects, including warehouses and data lakes.

| Dialect | Constructor | Placeholders | `RETURNING` |
| --- | --- | --- | --- |
| `orm.PostgresDialect{}` | `orm.NewPGX(database)` / `orm.NewPGXPool(pool)` / `orm.NewSQL(sqlDB, orm.PostgresDialect{})` | `$1, $2` | Yes |
| `orm.SQLiteDialect{}` | `orm.NewSQL(sqlDB, orm.SQLiteDialect{})` | `?` | Yes (SQLite 3.35+) |
| `orm.MySQLDialect{}` | `orm.NewSQL(sqlDB, orm.MySQLDialect{})` | `?` | No (`LastInsertId`) |

### `orm.Module` & `orm.ForFeature[T]`

Use one engine per connection pool. The following assembly takes a PostgreSQL `*sql.DB` named `sqlDB`, a configured `cache.Store` and your user service and controller constructors. Register a provider for every model the service receives. [Repository injection](/docs/orm-data/repository-injection) shows the complete HTTP route.

```go
engine := orm.NewSQL(sqlDB, orm.PostgresDialect{},
	orm.WithLogger(slog.Default()),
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
		Models:      []any{User{}, Profile{}, Post{}, Tag{}},
		AutoMigrate: true, // for an empty development database
	}),
	usersModule,
})
```

When `ModuleOptions.Engine` is nil, `orm.Module()` resolves `*db.DB` from Forest's container and creates a PostgreSQL engine using `ModuleOptions.Options`. When you supply an existing engine, configure the options on that engine. The module closes the supplied engine on shutdown.

`AutoMigrate` creates missing tables and indexes for the listed types during initialization. It cannot infer how to alter existing columns, migrate data or create a many-to-many join table from a slice alone. Declare those changes explicitly. For the examples that follow, `userRepo` and `postRepo` are repositories of `User` and `Post`. The snippets illustrate separate operations inside service methods.

---

## Type-Safe Queries (`Col[T]`), `Omit` & Pagination

[Build a cursor feed and stream an export](/docs/orm-data/pagination) without losing the first item on the next page.

A typed column checks the Go type of the value passed to a predicate. Its SQL name is still a string. The following query selects up to 50 administrative or editorial accounts on the Forest email domain and omits their password hashes.

```go
var (
	UserEmail  = orm.Column[string]("email")
	UserRole   = orm.Column[string]("role")
	PostStatus = orm.Column[string]("status")
)

users, err := userRepo.Query().
	Omit("password_hash").
	Filter(orm.And(
		UserEmail.ILike("%@forest.dev"),
		UserRole.In("admin", "editor"),
	)).
	OrderByExpr(UserEmail.Asc()).
	Limit(50).
	All(ctx)
```

`ILike` uses PostgreSQL's case-insensitive match or a lower-case comparison on other dialects. Combine alternatives inside `orm.Or` before passing them to `Filter`. For example, `Filter(UserRole.Eq("member"), orm.Or(UserEmail.Eq(first), UserEmail.Eq(second)))` requires a member account in either case. A top-level `OrFilter` can change how earlier constraints apply.

Use `Between` for inclusive endpoints, `IsNull` for a missing value and `In` for a typed list. An empty `In` matches no rows. Preview the complete selection with `ToSQL` before executing. A row loaded with `Omit` is incomplete. Avoid passing it to a full entity update.

### Offset & Cursor Pagination

A report with numbered pages needs a count plus the page read. A feed can fetch one extra row to check whether another page exists. Choose a stable order and keep the filters unchanged between requests.

```go
// Offset pagination (returns *orm.Page[Post] with Total, TotalPages, HasNext, HasPrev):
page, err := postRepo.Query().
	Filter(PostStatus.Eq("published")).
	OrderBy("id", orm.Desc).
	Paginate(ctx, 1, 20)

// Start with nil. Pass the returned NextCursor when HasMore is true.
cursorPage, err := postRepo.Query().
	Filter(PostStatus.Eq("published")).
	CursorPaginate(ctx, "id", lastSeenID, 25)
```

**In v0.6.0**, `Paginate` [counts groups after HAVING](/docs/orm-data/aggregates#count-the-right-thing), and `CursorPaginate` follows either ascending or descending order. Use `SimplePaginate` for numbered pages without totals. For ties or backward navigation, [build a keyset feed](/docs/orm-data/pagination#navigate-ties-in-both-directions) with `KeysetPaginate`. Each page type can build links from `c.Request().URL` and preserve the active filters.

---

## Relations & Scoped `Preload` / `PreloadWith`

[Load two parks and their trails](/docs/orm-data/relations) and assert the number of queries.

Use batched preloads to fetch related entities for a bounded set of users. A nested relation or an intermediate join table adds queries. The number of statements depends on which associations you request.

```go
// Basic preload (supports dot paths for nested relations):
users, err := userRepo.Query().
	Preload("Profile", "Posts.Tags").
	OrderBy("id", orm.Asc).Limit(25).All(ctx)

// Scoped preload: select/omit columns, filter, sort, and limit relation rows:
users, err = userRepo.Query().
	PreloadWith("Posts",
		orm.PreloadSelect("id", "author_id", "title", "status"),
		orm.PreloadOmit("body"),
		orm.PreloadFilter(PostStatus.Eq("published")),
		orm.PreloadOrderBy("id", orm.Desc),
		orm.PreloadLimit(10),
	).
	OrderBy("id", orm.Asc).Limit(25).All(ctx)
```

The limit of ten applies to the combined posts query across all selected authors. One prolific author can occupy all ten positions. For a per-author ranking use [a window function](/docs/orm-data/raw-sql). For a flat directory with repeated author names, [join the tables](/docs/orm-data/joins).

---

## Streaming (`iter.Seq2`), Scopes & Factories

### Streaming Large Result Sets

For a single-pass export, `Stream` iterates over rows and `StreamBatches` yields bounded groups. Check the error on each iteration. The stream does not run the regular preload pass or query cache. An HTTP warehouse executor can still buffer a complete response before exposing rows.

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

Define the status column at package scope and use these helpers to centralize the conditions shared by a feed and an export.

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

```

Inside a service method, derive a repository for visible posts and add the current author to this one query.

```go
publishedPosts := postRepo.WithScopes(Published())
mine, err := publishedPosts.Scoped(ForAuthor(42)).OrderBy("id", orm.Desc).Limit(25).All(ctx)
```

### Model `Factory[T]` for Seeds & Tests

Use [scopes and factories](/docs/orm-data/scopes-and-factories) to reproduce the same public and private records in a disposable database. `Make` returns an in-memory value. `Factory.CreateMany` inserts each row in sequence. Wrap those calls in `Engine.Seed` or a transaction if they must succeed together.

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

Attach [query budgets and SQL checks](/docs/orm-data/query-guardrails) to the engine before serving requests. The counter follows the context you pass to each operation.

```go
engine.Use(
	orm.BudgetMiddleware(orm.BudgetConfig{
		MaxDuration:          250 * time.Millisecond,
		CancelOnTimeout:      false,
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
posts, err := postRepo.Query().Limit(20).All(reqCtx)
fmt.Println(tracker.Count(), len(posts), err)
```

In strict mode, violations return `*orm.GuardrailError` matching `errors.Is(err, orm.ErrBudgetExceeded)` or `errors.Is(err, orm.ErrLintViolation)`. The tracker counts calls through middleware. Single-row operations such as `Count` and `INSERT ... RETURNING` take a separate path. Use a request deadline for the full lifetime of a streamed result.

---

## Native `pgvector` Embeddings

With the PostgreSQL vector extension installed, match the column size to the model's output dimension. The [vector search chapter](/docs/orm-data/vector-search) walks through two known vectors and checks the expected ordering.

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

Export a model contract during the build and verify the approved artifact against a deployment. The [live verifier](/docs/compatibility/schema-contracts) checks required table and column names. It allows additional columns and does not prove type, index, constraint or policy compatibility.

```go
// During the build, export the schema to an artifact directory.
if _, err := engine.ExportContractJSON("./schema/contract.json", User{}, Profile{}, Post{}, Tag{}); err != nil {
    return err
}

// In a deployment check, read the approved artifact unchanged.
raw, err := os.ReadFile("./schema/contract.json")
if err != nil { return err }
loaded, err := orm.ParseContractJSON(raw)
if err != nil { return err }
report, err := engine.VerifyContract(ctx, loaded)
if err != nil { return err }
return report.Err()
```

---

## PostgreSQL Row-Level Security (`RLSPolicy` & `WithRLS`)

Define the policy on the model, install its DDL in a migration and then set the verified tenant on each transaction. [Test the policy with the application role](/docs/orm-data/row-security) before enabling traffic.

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
		Using:     "tenant_id = NULLIF(current_setting('app.tenant_id', true), '')",
		WithCheck: "tenant_id = NULLIF(current_setting('app.tenant_id', true), '')",
	}}
}

```

In the request handler, use the tenant selected by your authorization check. The transaction issues a parameterized `SELECT set_config($1, $2, true)` before running the callback.

```go
docRepo := orm.NewRepository[TenantDoc](engine)
err := engine.WithRLS(ctx, map[string]string{"app.tenant_id": tenantID}, func(txCtx context.Context) error {
	_, err := docRepo.Query().Limit(25).All(txCtx)
	return err
})
```

---

## Read Replicas & Multi-Database Connections

[Verify which connection serves a transactional read](/docs/orm-data/transactions).

### Read/Write Replica Splitting

Pass replicas implementing [Executor](/reference/orm#Executor). Ordinary reads rotate across them. Writes and reads using an active ORM transaction context go to the primary. After commit, a separate read can observe replica lag. `Engine.Ping` can also select a replica. Check each connection individually for deployment readiness and close replica executors separately when their owner shuts down.

```go
engine := orm.NewSQL(primarySQL, orm.PostgresDialect{},
	orm.WithReadReplicas(replica1Exec, replica2Exec),
)
```

### Multi-Database `ConnectionsModule`

Use named connections when the analytics dataset has a different schema or freshness guarantee. The registry exposes `default` as the unnamed engine if supplied, otherwise `primary`. The named repository below always targets the analytics connection.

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

[Plan an additive migration](/docs/orm-data/migrations) and diagnose checksum drift.

Review pending changes and apply them in a dedicated deployment job. Forest records versions in `forest_orm_migrations`. This example adds an optional field to a pre-existing table.

```go
migrator := orm.NewMigrator(engine,
	orm.Migration{
		Version: "20261223_001",
		Name:    "user_bio",
		Up:      []string{`ALTER TABLE users ADD COLUMN bio TEXT`},
		Down:    []string{`ALTER TABLE users DROP COLUMN bio`},
	},
)

pendingSQL, err := migrator.DryRun(ctx)
if err != nil { return err }
fmt.Println(pendingSQL)
```

In v0.6.0, `Status` and `DryRun` read the primary without creating migration history. On PostgreSQL, SQLite and MySQL, missing history means every declared version is pending. After review, call `migrator.Up(ctx)`. Forest coordinates concurrent writers on those three engines. Read the [migration support matrix](/docs/orm-data/migrations#choose-a-migration-runner) for locking, rollback and recovery details. Older versions such as v0.5.0 can initialize history during preview. A deliberate `Rollback(ctx, 1)` runs the last applied change's down statements. In this example that would discard saved biographies.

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

Use a key that identifies the application, tenant and representation. [Remember](/reference/cache#Remember) coalesces simultaneous misses for the same key within one process. A key shared by loaders of different types or stores can produce the wrong result. With an authorized profile loader configured, tag related data for removal when the account changes.

```go
user, err := cache.Remember(ctx, store, "user:42", 5*time.Minute, func(ctx context.Context) (*User, error) {
	return userRepo.FindByID(ctx, 42)
})

// Tag-based group invalidation:
profile, err := cache.RememberWithTags(ctx, store, "profile:42", 5*time.Minute, []string{"users", "user:42"}, loader)
if tagger, ok := store.(cache.Tagger); ok {
    if err := tagger.InvalidateTag(ctx, "user:42"); err != nil { return err }
}

// Prefix individual store keys. Clear still delegates to the underlying store.
tenantCache := cache.WithNamespace(store, "tenant:acme")
```

### HTTP `CacheInterceptor` & ORM Query Caching

Cache complete responses only for public content or with an explicit key that includes every relevant input. For a shared public feed, [query caching](/docs/orm-data/query-caching) can be a narrower choice. A custom key replaces the SQL and parameters in the cache identity. Invalidate it after changes or accept a bounded delay.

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
	OrderBy("id", orm.Desc).Limit(10).
	Cache(time.Minute, "featured_posts").
	All(ctx)
```
