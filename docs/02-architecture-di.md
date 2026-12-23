# Architecture & Dependency Injection

Forest organizes applications around **composable Modules**, a **type-safe Dependency Injection (DI) container**, **deterministic lifecycle hooks**, and a **layered HTTP request pipeline**.

---

## Modules

A `forest.Module` groups related providers, controllers, child module imports, pipeline components, and lifecycle hooks into a cohesive vertical slice.

```go
usersModule := forest.NewModule("users").
	Imports(authModule, auditModule).
	Prefix("/users").
	Providers(
		orm.ForFeature[User](),
		forest.Provider(NewUsersService),
		forest.Bind[UserLookup, *UsersService](),
	).
	Controllers(NewUsersController).
	Exports(forest.TypeOf[UserLookup]()).
	Guards(auth.AuthGuard("jwt"))
```

### Module Builder Methods

| Method | Purpose |
| --- | --- |
| `forest.NewModule(name)` | Creates a named module |
| `.Imports(mods...)` | Declares child modules initialized before this module (post-order topological sort with cycle detection) |
| `.Providers(defs...)` | Registers DI providers (`Provider`, `Value`, `Factory`, `ScopedProvider`, `TransientProvider`, `Bind`, etc.) |
| `.Controllers(ctrls...)` | Registers `Controller` instances or auto-wired controller constructor functions |
| `.Exports(types...)` | Declares exported `reflect.Type`s (use `forest.TypeOf[T]()`) |
| `.Global()` | Marks the module as globally visible across the application (ideal for DB, Cache, Auth, Metrics) |
| `.Prefix(path)` | Prepends a base path to every controller in this module (combined with `WithGlobalPrefix` and `PrefixedController.Prefix()`) |
| `.SkipGlobalPrefix()` | Opts the module out of `forest.WithGlobalPrefix(...)` — ideal for `/metrics`, `/graphql`, `/mcp`, or `/webhooks` |
| `.Middleware(...)`, `.Guards(...)`, `.Interceptors(...)`, `.Pipes(...)`, `.Filters(...)` | Attaches module-scoped pipeline components to every route registered by this module's controllers |
| `.OnInit(...)`, `.OnBootstrap(...)`, `.OnShutdown(...)`, `.OnDestroy(...)` | Registers module-level lifecycle callbacks receiving `(ctx context.Context, c *forest.Container) error` |

### Module Resolution Order

When `app.Init(ctx)` runs, Forest flattens your module graph in **post-order** (imported modules before importers), deduplicates shared `*forest.Module` pointers, and fails fast if a circular module import exists:

```text
forest: circular module import detected involving "billing"
```

---

## Dependency Injection Container

Forest's `forest.Container` resolves dependencies by Go type (concrete types, pointer types, and interfaces). All constructor parameters are wired automatically, and constructors may return either `(T)` or `(T, error)`.

### Provider Registration Primitives

| Function | Lifetime (`Scope`) | Description |
| --- | --- | --- |
| `forest.Provider(ctor)` | `ScopeSingleton` | Auto-wires constructor arguments and caches one shared instance for the app |
| `forest.Value[T](val)` | `ScopeSingleton` | Registers an already-constructed value or interface |
| `forest.Factory[T](fn)` | `ScopeSingleton` | Explicit factory `func(c *forest.Container) (T, error)` |
| `forest.ScopedProvider(ctor)` | `ScopeRequest` | Creates one fresh instance per HTTP request (stored in `ctx.Container()` child container) |
| `forest.ScopedFactory[T](fn)` | `ScopeRequest` | Explicit request-scoped factory |
| `forest.TransientProvider(ctor)` | `ScopeTransient` | Constructs a brand-new instance on every `Resolve` call |
| `forest.TransientFactory[T](fn)` | `ScopeTransient` | Explicit transient factory |
| `forest.Bind[Iface, Impl]()` | Delegates to `Impl` | Aliases interface `Iface` to concrete implementation `Impl` (panics at registration time if `Impl` does not implement `Iface`) |

### Constructor Auto-Wiring & Interface Binding

```go
type Mailer interface {
	Send(to, subject, body string) error
}

type SMTPMailer struct {
	logger *slog.Logger
}

// *slog.Logger and *forest.App are registered automatically by Forest.
func NewSMTPMailer(logger *slog.Logger) *SMTPMailer {
	return &SMTPMailer{logger: logger}
}

func (m *SMTPMailer) Send(to, subject, body string) error {
	m.logger.Info("sending mail", "to", to, "subject", subject)
	return nil
}

type InviteService struct {
	mailer Mailer
}

func NewInviteService(mailer Mailer) *InviteService {
	return &InviteService{mailer: mailer}
}

inviteModule := forest.NewModule("invites").
	Providers(
		forest.Provider(NewSMTPMailer),
		forest.Bind[Mailer, *SMTPMailer](),
		forest.Provider(NewInviteService),
	)
```

> **Tip:** If an interface has **exactly one** concrete implementation registered in the container, Forest can also resolve it automatically as an unambiguous fallback — though explicit `forest.Bind[Iface, Impl]()` is recommended for clarity and compile-time safety.

### Request-Scoped & Transient Providers

Every incoming HTTP request gets an isolated child container (`rootContainer.Child()`), sharing singleton instances with the root while isolating `ScopeRequest` instances:

```go
type RequestAudit struct {
	StartedAt time.Time
	Events    []string
}

func NewRequestAudit() *RequestAudit {
	return &RequestAudit{StartedAt: time.Now()}
}

// Register as request-scoped:
auditModule := forest.NewModule("audit").
	Providers(forest.ScopedProvider(NewRequestAudit))

// Resolve inside any handler, guard, or interceptor on that request:
audit, err := forest.Inject[*RequestAudit](ctx)
```

### Struct Field Injection with `Populate`

For pre-constructed structs or controllers, `container.Populate(target)` injects exported fields tagged with `inject:""`. Pre-constructed controllers passed to `.Controllers(&MyController{})` have `Populate` called automatically during `app.Init`:

```go
type HealthController struct {
	Logger *slog.Logger `inject:""`
	Cache  cache.Store  `inject:""`
}

func (c *HealthController) Routes(r *forest.Router) {
	r.GET("/ping", func(ctx *forest.Ctx) error {
		return ctx.OK(map[string]string{"status": "pong"})
	})
}
```

### Resolution Helpers & Test Overrides

```go
svc, err := forest.Resolve[*UsersService](app.Container())
svc = forest.MustResolve[*UsersService](app.Container())
exists := forest.Has[*UsersService](app.Container())

// Inside HTTP handlers (uses the request's child container):
svc, err = forest.Inject[*UsersService](ctx)
svc = forest.MustInject[*UsersService](ctx)

// Swap any provider before app.Init() (used heavily in tests):
app.Container().Override(forest.Value[Mailer](fakeMailer))
```

### Startup Validation & Cycle Detection

During `app.Init(ctx)`, Forest calls `container.ResolveAll()` to eagerly instantiate all singleton providers in dependency order. Missing providers and circular dependencies fail immediately at startup with a clear dependency chain:

```text
forest: DI initialization failed: while constructing *users.Service (arg 0: *billing.Service):
forest: circular dependency detected: *users.Service -> *billing.Service -> *users.Service
```

---

## Lifecycle Hooks

Forest supports both **interface-based hooks on provider structs** and **callback hooks on `*forest.Module`**, executed in deterministic topological order.

### Lifecycle Interfaces

```go
type OnModuleInit interface {
	OnModuleInit(ctx context.Context) error
}

type OnAppBootstrap interface {
	OnAppBootstrap(ctx context.Context) error
}

type BeforeShutdown interface {
	BeforeShutdown(ctx context.Context) error
}

type OnModuleDestroy interface {
	OnModuleDestroy(ctx context.Context) error
}
```

### Execution Order

| Phase | Trigger | Order | Typical Use |
| --- | --- | --- | --- |
| 1. `OnModuleInit` | End of `app.Init(ctx)` | Instantiation order (providers, then module `.OnInit`) | Verify DB connectivity, run migrations, warm caches, register resolvers |
| 2. `OnAppBootstrap` | `app.Bootstrap(ctx)` (called by `app.Listen`) | Instantiation order (providers, then module `.OnBootstrap`) | Start background queue workers, cron schedulers, microservice listeners |
| 3. `BeforeShutdown` | `SIGINT`/`SIGTERM` or `app.Close(ctx)` | Reverse order (before HTTP drain) | Stop accepting new jobs, mark readiness probe draining |
| 4. HTTP Drain | `http.Server.Shutdown(ctx)` | Bounded by `WithShutdownTimeout` (default `15s`) | Finish in-flight HTTP requests cleanly |
| 5. `OnModuleDestroy` | After HTTP drain | Reverse order (module `.OnDestroy`, then providers) | Close DB pools, Redis clients, gRPC connections, flush trace buffers |

Example provider implementing lifecycle interfaces:

```go
type SearchIndexer struct {
	client *http.Client
	cancel context.CancelFunc
}

func (s *SearchIndexer) OnModuleInit(ctx context.Context) error {
	// Verify connectivity before the HTTP server opens its port.
	return nil
}

func (s *SearchIndexer) OnAppBootstrap(ctx context.Context) error {
	bgCtx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go s.runWorker(bgCtx)
	return nil
}

func (s *SearchIndexer) BeforeShutdown(ctx context.Context) error {
	if s.cancel != nil {
		s.cancel()
	}
	return nil
}

func (s *SearchIndexer) OnModuleDestroy(ctx context.Context) error {
	s.client.CloseIdleConnections()
	return nil
}
```

---

## Request Lifecycle Pipeline

Every matched HTTP request executes through Forest's compiled pipeline in a fixed, predictable order:

```text
HTTP Request
  └─ Middleware          (Recover, RequestID, Helmet, CORS, Compress, Logger)
       └─ Guards         (Authentication, RBAC, Scopes, Policies, Feature Flags)
            └─ Interceptors  (Tracing, Metrics, Caching, Serialization — before & after)
                 └─ Pipes    (DTO transformation / sanitization on typed handlers)
                      └─ Handler (Typed Handle[Req, Res] or HandlerFunc)
                           └─ Exception Filters (Structured JSON / custom error responses)
```

### Layer Scoping & Precedence

Each pipeline layer can be registered at **four scopes**, merged from outermost to innermost:

1. **Global (`app`)**: `app.Use`, `app.UseGuards`, `app.UseInterceptors`, `app.UsePipes`, `app.UseFilters`
2. **Module (`*forest.Module`)**: `mod.Middleware`, `mod.Guards`, `mod.Interceptors`, `mod.Pipes`, `mod.Filters`
3. **Router / Group (`*forest.Router`)**: `r.Use`, `r.Guards`, `r.Interceptors`, `r.Pipes`, `r.Filters`
4. **Route (`*forest.RouteBuilder`)**: `r.GET(...).Use(...).Guards(...).Interceptors(...).Pipes(...).Filters(...)`

> **Note on 404 & 405 responses:** Even when no route matches, Forest runs your **global middleware and exception filters** around the `404 Not Found` / `405 Method Not Allowed` handler so `CORS`, `RequestID`, `Logger`, and custom error formats still apply.

### Writing Custom Pipeline Components

```go
// Middleware: wraps the entire downstream chain.
func TimingHeader() forest.Middleware {
	return func(next forest.HandlerFunc) forest.HandlerFunc {
		return func(ctx *forest.Ctx) error {
			start := time.Now()
			err := next(ctx)
			ctx.SetHeader("X-Response-Time", time.Since(start).String())
			return err
		}
	}
}

// Guard: returns (true, nil) to proceed, (false, nil) for 403, or (false, err) for a custom status.
func TenantHeaderGuard() forest.Guard {
	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		tenantID := ctx.Header("X-Tenant-ID")
		if tenantID == "" {
			return false, forest.BadRequest("missing X-Tenant-ID header")
		}
		ctx.Set("tenant_id", tenantID)
		return true, nil
	})
}

// Interceptor: runs before and after the handler.
func EnvelopeInterceptor() forest.Interceptor {
	return forest.InterceptorFunc(func(ctx *forest.Ctx, next forest.HandlerFunc) error {
		ctx.SetHeader("X-Powered-By", "Forest")
		return next(ctx)
	})
}

// Pipe: transforms a bound DTO before validation runs.
func NormalizeEmailPipe() forest.Pipe {
	return forest.PipeFunc(func(_ *forest.Ctx, value any) (any, error) {
		if dto, ok := value.(SignupReq); ok {
			dto.Email = strings.ToLower(strings.TrimSpace(dto.Email))
			return dto, nil
		}
		return value, nil
	})
}
```

---

## `HTTPError` & Exception Filters

Returning an error from any handler, middleware, guard, interceptor, or pipe automatically invokes the active `ExceptionFilter` chain (evaluated from **most specific to most general**, falling back to `DefaultExceptionFilter`).

### Built-In `HTTPError` Constructors

```go
forest.BadRequest("invalid cursor %q", cursor)       // 400 bad_request
forest.Unauthorized("token expired")                 // 401 unauthorized
forest.Forbidden("admin role required")              // 403 forbidden
forest.NotFound("project %d not found", id)          // 404 not_found
forest.MethodNotAllowed("method not allowed")        // 405 method_not_allowed
forest.Conflict("email already registered")          // 409 conflict
forest.UnprocessableEntity("invalid state change")   // 422 unprocessable_entity
forest.TooManyRequests("quota exhausted")            // 429 too_many_requests
forest.InternalServerError("payment gateway failed") // 500 internal_error
forest.ServiceUnavailable("maintenance window")      // 503 service_unavailable
```

Every `*forest.HTTPError` supports immutable fluent enrichment:

```go
return forest.Conflict("seat limit reached").
	WithCode("SEAT_LIMIT_EXCEEDED").
	WithDetails(map[string]any{"limit": 10, "current": 10}).
	WithCause(err) // logged internally, never leaked to clients unless WithDebugErrors(true)
```

By default, `DefaultExceptionFilter` writes structured JSON including `request_id` (when `forest.RequestID()` is active):

```json
{
  "status": 409,
  "code": "SEAT_LIMIT_EXCEEDED",
  "message": "seat limit reached",
  "details": { "limit": 10, "current": 10 },
  "request_id": "a1b2c3d4e5f6"
}
```

`forest.ValidationErrors` returned by `forest.Validate` are automatically converted by `forest.AsHTTPError(err)` into `422 Unprocessable Entity` with `code: "validation_error"` and a `details` array of `FieldError{Field, Rule, Message}`.

### Custom `ExceptionFilter`

Implement `forest.ExceptionFilter` (or wrap a function with `forest.ExceptionFilterFunc`) to translate domain errors (such as `orm.ErrNotFound`) into HTTP responses or emit RFC 7807 Problem Details:

```go
func DomainErrorFilter() forest.ExceptionFilter {
	return forest.ExceptionFilterFunc(func(ctx *forest.Ctx, err error) bool {
		if errors.Is(err, orm.ErrNotFound) {
			_ = ctx.JSON(http.StatusNotFound, map[string]any{
				"type":       "https://api.example.com/errors/not-found",
				"title":      "Resource Not Found",
				"status":     404,
				"request_id": ctx.RequestID(),
			})
			return true // handled; stop running outer filters
		}
		return false // delegate to next filter / DefaultExceptionFilter
	})
}

// Register globally, per module, per group, or per route:
app.UseFilters(DomainErrorFilter())
```
