# Reliability & Standalone Applications

Forest includes a complete cloud-native **Reliability** suite (Resilience, Idempotency Keys, Transactional Outbox & Consumer Inbox, Distributed Locks with fencing tokens, and Kubernetes-ready Health Checks) alongside headless **Standalone Applications** (`CreateApplicationContext`, `ModuleRef`, `LazyModuleLoader`, and full shutdown hooks).

---

## 1. Standalone Applications (`forest`)

Run your Forest DI container, modules, and lifecycle hooks **without opening any network port** — ideal for CLI tools, scheduled CRON runners, queue workers, and serverless handlers.

```go
ctx := context.Background()

// Initialize & bootstrap headless DI container (skips HTTP route/controller mounting):
app, err := forest.CreateApplicationContext(ctx, []*forest.Module{
	BillingModule,
	TasksModule,
})
if err != nil {
	log.Fatal(err)
}
defer app.Close(ctx)

// Strict module-scoped lookup (app.select(TasksModule).get(TasksService, { strict: true })):
tasksRef, err := app.Select("tasks")
tasksSvc, err := forest.GetFrom[*TasksService](tasksRef, true)

// Request/Transient scoped resolution outside HTTP:
jobSvc, err := forest.ResolveScopedFrom[*RequestScopedWorker](tasksRef)

// Dynamic DI instantiation of an unregistered constructor:
helper, err := forest.CreateFrom[*ReportHelper](tasksRef, NewReportHelper)

// Lazy-load heavy modules on demand after startup:
loader, _ := forest.Resolve[*forest.LazyModuleLoader](app.Container())
reportsRef, err := loader.Load(ctx, func() *forest.Module { return ReportsModule })
```

For long-running headless workers/daemons that stay alive until `SIGINT` / `SIGTERM`:

```go
app := forest.New([]*forest.Module{WorkerModule}, forest.WithStandalone(true))
log.Fatal(app.RunStandaloneSignals()) // triggers BeforeShutdown -> OnModuleDestroy -> OnAppShutdown(sig)
```

---

## 2. Resilience Policies (`resilience/`)

Package `github.com/nuulabhq/goforest/resilience` implements **Timeout**, **Retry** (exponential backoff + jitter), **Circuit Breaker** (Closed / Open / Half-Open with consecutive count and failure-ratio thresholds), **Bulkhead** concurrency isolation, **Fallback**, and speculative **Hedging**.

```go
app := forest.New([]*forest.Module{
	resilience.Module(resilience.Config{
		Defaults: &resilience.PolicyConfig{
			Timeout: 5 * time.Second,
			Retry:   &resilience.RetryConfig{MaxAttempts: 3, BaseDelay: 200 * time.Millisecond, Jitter: true},
		},
		Presets: map[string]resilience.PolicyConfig{
			"carrier": {
				Timeout: 2 * time.Second,
				CircuitBreaker: &resilience.CircuitBreakerConfig{
					FailureThreshold: 5,
					ResetTimeout:     15 * time.Second,
				},
				Bulkhead: &resilience.BulkheadConfig{MaxConcurrent: 20, MaxQueue: 10},
			},
		},
	}),
})

// Apply directly on any HTTP route (auto-maps Timeout -> 504, Open Circuit -> 503 + Retry-After):
r.GET("/shipping/quotes", getQuotes).Interceptors(
	resilience.PresetInterceptor("carrier", func(c *forest.Ctx, _ error) error {
		return c.OK(map[string]any{"price": 5.00, "fallback": true})
	}),
)

// Or programmatically inside services:
quote, err := resilience.ExecuteWithFallback(ctx, policy, fetchCarrierQuote, flatRateFallback)
```

---

## 3. Idempotency Keys (`idempotency/`)

Package `github.com/nuulabhq/goforest/idempotency` implements the IETF `Idempotency-Key` specification with atomic in-flight locks (`409 Conflict` + `Retry-After`), SHA-256 request payload fingerprinting (`422 Unprocessable Entity` on mismatch), exact status/header/body replay (`Idempotent-Replayed: true`), optional **AES-256-GCM receipt encryption**, and Memory / Redis / SQL stores.

```go
store := idempotency.NewSQLStore(sqlDB, true) // PostgreSQL (or NewRedisStore / NewMemoryStore)
_ = store.AutoMigrate(ctx)

r.POST("/payments/charge", chargeHandler).Interceptors(
	idempotency.Interceptor(idempotency.Config{
		Store:         store,
		RequireKey:    true,
		ResponseTTL:   24 * time.Hour,
		EncryptionKey: aes256Key, // optional 32-byte key to encrypt stored receipts at rest
	}),
)

// Works across GraphQL mutations & microservice/message handlers too:
receipt, replayed, err := idempotency.Once(ctx, store, "order:"+orderID, input, 24*time.Hour, func(ctx context.Context) (Receipt, error) {
	return processOrder(ctx, input)
})
```

---

## 4. Transactional Outbox & Consumer Inbox (`outbox/`)

Package `github.com/nuulabhq/goforest/outbox` solves the dual-write problem by writing domain events inside the exact same SQL transaction as your business tables, then relaying them asynchronously with `FOR UPDATE SKIP LOCKED` leasing, exponential backoff, and a Dead-Letter Queue (`ListDead` / `ReplayDead`).

```go
store := outbox.NewSQLStore(sqlDB, true)
_ = store.AutoMigrate(ctx)

// Inside your database transaction:
tx, _ := sqlDB.BeginTx(ctx, nil)
// ... INSERT INTO orders ...
msg, _ := outbox.NewMessage("order.created", order, outbox.WithKey(order.ID))
_ = store.EnqueueTx(ctx, tx, msg)
_ = tx.Commit()

// Background relay (auto-started/stopped via outbox.Module(relay)):
relay := outbox.NewRelay(outbox.RelayConfig{
	Store:     store,
	Publisher: brokerPublisher,
	BatchSize: 50,
})

// Consumer-side Idempotent Inbox guarantees effectively-once side effects:
inbox := outbox.NewInbox(outbox.NewSQLInboxStore(sqlDB, true))
processed, err := inbox.ProcessOnce(ctx, "billing-consumer", msg.ID, func(ctx context.Context) error {
	return issueInvoice(ctx, msg.Payload)
})
```

---

## 5. Distributed Locks (`lock/`)

Package `github.com/nuulabhq/goforest/lock` coordinates exclusive access across horizontally scaled instances with **monotonic fencing tokens**, background **lease auto-renewal watchdogs**, automatic **lease-loss context cancellation**, and Memory / Redis / SQL / PostgreSQL advisory-lock (`pg_try_advisory_lock`) backends.

```go
mgr := lock.NewManager(lock.NewRedisStore(redisClient)) // or NewSQLStore / NewPostgresAdvisoryStore / NewMemoryStore

// Critical section with fencing token + auto-renewal watchdog:
err := mgr.WithLock(ctx, "inventory:"+sku, func(lockCtx context.Context, lease *lock.Lease) error {
	token := lease.FencingToken() // monotonically increasing fencing token
	return updateInventory(lockCtx, sku, token)
}, lock.WithTTL(15*time.Second), lock.WithWait(3*time.Second), lock.WithAutoRenew(true))

// Scheduled job wrappers (NestJS @OnOneInstance() & @WithoutOverlapping()):
sched.Every(5*time.Minute, "nightly-billing",
	lock.WithoutOverlapping(mgr, "nightly-billing", runBilling),
)
```

---

## 6. Health Checks & Observe MCP

- **Zero-Downtime Readiness:** During `app.Close()` / `CloseWithSignal()`, `GET /ready` immediately flips to `503 Service Unavailable {"status":"shutting_down"}` so load balancers drain traffic cleanly.
- **Built-in Indicators:** `forest.DBHealthCheck`, `forest.PingHealthCheck`, `forest.DiskHealthCheck`, `forest.MemoryHealthCheck`, `forest.GoroutineHealthCheck`, `forest.HTTPPingHealthCheck`, `observe.ORMHealthCheck`, and `observe.RedisHealthCheck`.
- **Observe MCP Server:** Expose live production analytics, per-operation latency, trace waterfalls, recent errors, and the DI module graph to Claude Code / Cursor / IDE agents with one line:

```go
observe.RegisterMCPTools(mcpServer, observeCollector, app)
```

---

**Previous**: [23 Real-World Example Apps](14-examples.md) · **Home**: [Getting Started](01-getting-started.md)
