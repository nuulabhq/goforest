# Reliability & Standalone Applications

A permit application needs different safeguards at each step. Use a bounded retry policy for reading conditions, an idempotency key for a repeated submission and an outbox for recording the downstream notification. A command or worker can run those same services without mounting HTTP routes.

For a one-shot task, register your application service, resolve it once, call the operation and close Forest even when it fails.

```go
package example

import (
	"context"
	"errors"

	"github.com/nuulabhq/goforest"
)

type Reconcile func(context.Context) error

func Run(ctx context.Context, task Reconcile) (err error) {
	module := forest.NewModule("permits").Providers(forest.Value(task))
	app, err := forest.CreateApplicationContext(ctx, []*forest.Module{module})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, app.Close(nil)) }()
	reconcile, err := forest.Resolve[Reconcile](app.Container())
	if err != nil {
		return err
	}
	return reconcile(ctx)
}
```

Pass an existing method such as `permits.Reconcile` to `Run`. The function returns after the task and cleanup finish. For a process that repeatedly consumes jobs, use the [standalone worker lifecycle](/docs/reliability-standalone/standalone-jobs) and decide how it should handle concurrent runs.

## 1. Standalone Applications (`forest`)

[Observe the shutdown sequence](/docs/reliability-standalone/graceful-shutdown) and readiness changes.

A [standalone job](/docs/reliability-standalone/standalone-jobs) runs dependency injection and lifecycle hooks without mounting the Forest HTTP server. A module that starts its own listener can still open a port. These examples assume named task and reporting modules supplied by your application.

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
defer app.Close(nil)

// Strict module-scoped lookup (app.select(TasksModule).get(TasksService, { strict: true })):
tasksRef, err := app.Select("tasks")
if err != nil { return err }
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
return app.RunStandaloneSignals() // returns after cleanup
```

---

## 2. Resilience Policies (`resilience/`)

[Test retries and timeouts](/docs/reliability-standalone/retries) against a failing dependency.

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

[Replay a write with the same key](/docs/reliability-standalone/idempotency).

The [idempotency interceptor](/reference/idempotency#Interceptor) reserves a key, compares request fingerprints and stores a response for later retries. An in-flight duplicate receives `409` and a changed fingerprint receives `422`. Authenticate and scope each key to its owner before allowing replay. Add a unique database constraint to guard against a crash between committing the write and saving the receipt.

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

Write the order and its event in one SQL transaction, then publish the event from a relay. The [outbox and inbox guide](/docs/reliability-standalone/outbox-inbox) shows the complete transaction, retries and recovery steps. PostgreSQL claims use `FOR UPDATE SKIP LOCKED`.

```go
store := outbox.NewSQLStore(sqlDB, true)
if err := store.AutoMigrate(ctx); err != nil { return err }

// Inside the order creation function:
tx, err := sqlDB.BeginTx(ctx, nil)
if err != nil { return err }
defer tx.Rollback()
if err := saveOrder(ctx, tx, order); err != nil { return err }
msg, err := outbox.NewMessage("order.created", order, outbox.WithKey(order.ID))
if err != nil { return err }
if err := store.EnqueueTx(ctx, tx, msg); err != nil { return err }
if err := tx.Commit(); err != nil { return err }

// Background relay (auto-started/stopped via outbox.Module(relay)):
relay := outbox.NewRelay(outbox.RelayConfig{
	Store:     store,
	Publisher: brokerPublisher,
	BatchSize: 50,
})

// In the consuming service, initialize the inbox table during setup.
seen := outbox.NewSQLInboxStore(sqlDB, true)
if err := seen.AutoMigrate(ctx); err != nil { return err }
inbox := outbox.NewInbox(seen)
processed, err := inbox.ProcessOnce(ctx, "billing-consumer", msg.ID, func(ctx context.Context) error {
	return issueInvoice(ctx, msg.Payload)
})
```

---

## 5. Distributed Locks (`lock/`)

Use [leases](/docs/reliability-standalone/locks) to limit overlap while a job runs. Pick a shared store for multiple replicas. When a stale write must be rejected, compare the fencing token in the storage update itself. The memory and PostgreSQL advisory adapters generate process-local tokens.

```go
mgr := lock.NewManager(lock.NewRedisStore(redisClient)) // or NewSQLStore / NewPostgresAdvisoryStore / NewMemoryStore

// Critical section with fencing token + auto-renewal watchdog:
err := mgr.WithLock(ctx, "inventory:"+sku, func(lockCtx context.Context, lease *lock.Lease) error {
	token := lease.FencingToken() // monotonically increasing fencing token
	return updateInventory(lockCtx, sku, token)
}, lock.WithTTL(15*time.Second), lock.WithWait(3*time.Second), lock.WithAutoRenew(true))

// Scheduled job wrappers (NestJS @OnOneInstance() & @WithoutOverlapping()):
if err := sched.Every("billing", 5*time.Minute,
	lock.WithoutOverlapping(mgr, "billing", runBilling),
); err != nil { return err }
```

---

## 6. Health Checks & Observe MCP

- During `CloseWithSignal` the built-in readiness handler returns `503` with `{"status":"shutting_down"}` while requests can still reach it. Configure your load balancer to check this endpoint and allow time for draining.
- **Built-in Indicators:** `forest.DBHealthCheck`, `forest.PingHealthCheck`, `forest.DiskHealthCheck`, `forest.MemoryHealthCheck`, `forest.GoroutineHealthCheck`, `forest.HTTPPingHealthCheck`, `observe.ORMHealthCheck`, and `observe.RedisHealthCheck`.
- Register Observe tools on an authorized MCP server to query application telemetry. Configure the collector and limit access to operational data before exposing the tools.

```go
observe.RegisterMCPTools(mcpServer, observeCollector, app)
```
