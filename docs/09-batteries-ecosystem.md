# Storage, Mail, Notify, CQRS, Flags & i18n

Forest brings the batteries-included developer experience of Laravel and NestJS to pure Go. Every package ships with a global DI `Module(...)` constructor, clean interfaces, and zero-setup in-memory defaults for fast tests.

---

## 1. File Storage (`storage/`)

Package `github.com/nuulabhq/goforest/storage` provides a Laravel Storage / Flysystem-style unified `Disk` interface across local filesystems, memory, and S3-compatible object stores.

### Drivers

| Driver | Constructor | Highlights |
| --- | --- | --- |
| `MemoryDisk` | `storage.NewMemoryDisk(baseURLAndSecret...)` | Concurrency-safe in-memory disk for tests & ephemeral state |
| `LocalDisk` | `storage.NewLocalDisk(dir, baseURLAndSecret...)` | Path-traversal-safe local storage + `forest.TemporarySignedURL` |
| `S3Disk` | `storage.NewS3Disk(storage.S3Config{...})` | Zero-dependency pure-Go AWS SigV4 for AWS S3, Cloudflare R2, and MinIO, with `SignedURL` (GET) & `PresignedPutURL` (PUT) |

### Multi-Disk `Manager` & DI `Module`

```go
package main

import (
	"context"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/storage"
)

func setupStorage() *storage.Manager {
	local, err := storage.NewLocalDisk("./uploads", "https://cdn.example.com/files", "url-signing-secret")
	if err != nil {
		panic(err)
	}

	r2 := storage.NewS3Disk(storage.S3Config{
		Endpoint:        "https://<account>.r2.cloudflarestorage.com",
		Region:          "auto",
		Bucket:          "app-assets",
		AccessKeyID:     "AKIA...",
		SecretAccessKey: "secret...",
		ForcePathStyle:  true, // required for MinIO / custom endpoints
	})

	return storage.NewManager(local).
		Register("local", local).
		Register("r2", r2).
		Default("r2")
}

// Register in forest.New([]*forest.Module{ storage.Module(setupStorage()), ... })
func uploadAvatar(ctx context.Context, mgr *storage.Manager, data []byte) (string, error) {
	disk := mgr.Disk("r2")
	if err := disk.PutBytes(ctx, "avatars/u-42.png", data, "image/png"); err != nil {
		return "", err
	}
	return disk.SignedURL(ctx, "avatars/u-42.png", 15*time.Minute)
}
```

For direct browser uploads to S3/R2/MinIO, call `s3Disk.PresignedPutURL("uploads/report.pdf", 10*time.Minute)`.

---

## 2. Transactional Mail (`mail/`)

Package `github.com/nuulabhq/goforest/mail` provides `Mailer`, pure-Go MIME email construction (`BuildMIME`), template rendering, queue integration, and test assertions.

### Drivers

| Driver | Constructor | Use Case |
| --- | --- | --- |
| `SMTPDriver` | `mail.NewSMTPDriver(mail.SMTPConfig{...})` | Pure-Go `net/smtp` with implicit TLS (465) or STARTTLS (587) & base64 attachments |
| `ResendDriver` | `mail.NewResendDriver(apiKey, endpoint...)` | Resend HTTP API (or compatible endpoint) |
| `FakeDriver` | `mail.NewFakeDriver()` | Captures emails in memory (`Sent()`, `HasSentTo(email, subjectSubstr...)`, `Reset()`) |

### Sending, Templates & Background Queues

```go
package emails

import (
	"context"
	"embed"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mail"
	"github.com/nuulabhq/goforest/queue"
)

//go:embed templates/*.html
var tmplFS embed.FS

func setupMail() *mail.Mailer {
	driver := mail.NewSMTPDriver(mail.SMTPConfig{
		Host:        "smtp.postmarkapp.com",
		Port:        587,
		Username:    "token",
		Password:    "token",
		UseStartTLS: true,
	})
	return mail.New(driver, "noreply@example.com")
}

// Register mail.Module(mailer) in forest.New(...)
func sendWelcome(ctx context.Context, m *mail.Mailer, q queue.Queue) error {
	// 1. Render an html/template directly from fs.FS
	if err := m.SendTemplate(ctx, tmplFS, "templates/*.html", "welcome.html",
		map[string]any{"Name": "Ada"},
		mail.Message{To: []string{"ada@example.com"}, Subject: "Welcome to Forest"},
	); err != nil {
		return err
	}

	// 2. Or enqueue asynchronously onto queue.Queue (job type: mail.QueueJobType)
	return m.SendQueued(ctx, q, mail.Message{
		To:      []string{"ops@example.com"},
		Subject: "Daily Digest",
		Text:    "All systems healthy.",
	})
}

// Register worker handler:
// worker.Handle(mail.QueueJobType, mailer.QueueHandler())
```

---

## 3. Multi-Channel Notifications (`notify/`)

Package `github.com/nuulabhq/goforest/notify` fans a single `Notification` out concurrently across any combination of channels using `errors.Join` to collect partial failures.

### Built-In Channels

| Channel | Name | Backing Dependency |
| --- | --- | --- |
| `MailChannel` | `"mail"` | `*mail.Mailer` |
| `DatabaseChannel` | `"database"` | `notify.InboxStore` (default `NewMemoryInboxStore()` with `List`, `MarkRead`, `UnreadCount`) |
| `WebhookChannel` | `"webhook"` | Slack (`text`) & Discord (`content`) compatible JSON webhook POST |
| `RealtimeChannel` | `"realtime"` | `*forest.WSGateway` (emits `"notification"` to `target.Room` or `"user:<UserID>"`) |

```go
inbox := notify.NewMemoryInboxStore()
disp := notify.NewDispatcher(
	notify.NewMailChannel(mailer),
	notify.NewDatabaseChannel(inbox),
	notify.NewWebhookChannel("https://hooks.slack.com/services/..."),
	notify.NewRealtimeChannel(wsGateway),
)

// Register notify.Module(disp) in forest.New(...)
err := disp.Send(ctx, notify.Target{
	UserID: "usr_42",
	Email:  "ada@example.com",
}, notify.Notification{
	Type:     "invoice.paid",
	Title:    "Invoice Paid",
	Body:     "Invoice #1042 ($99.00) was settled.",
	Channels: []string{"mail", "database", "realtime"},
	Data:     map[string]any{"invoice_id": 1042},
})
```

---

## 4. CQRS (`cqrs/`)

Package `github.com/nuulabhq/goforest/cqrs` brings NestJS `@nestjs/cqrs` to Go with compile-time generic `CommandBus`, `QueryBus`, `AggregateRoot` domain events, and reactive `SagaBus`.

```go
package orders

import (
	"context"

	"github.com/nuulabhq/goforest/cqrs"
	"github.com/nuulabhq/goforest/events"
)

type PlaceOrderCmd struct {
	UserID string
	Amount int
}

type OrderPlacedEvt struct {
	OrderID string
	UserID  string
}

type GetOrderQuery struct{ OrderID string }

type OrderAggregate struct {
	cqrs.AggregateRoot
	ID string
}

func (o *OrderAggregate) Place(userID string) {
	o.Record("order.placed", OrderPlacedEvt{OrderID: o.ID, UserID: userID})
}

func WireCQRS(cmds *cqrs.CommandBus, queries *cqrs.QueryBus, sagas *cqrs.SagaBus, bus *events.Bus) {
	// Register 1-to-1 typed Command handler
	cqrs.RegisterCommand(cmds, func(ctx context.Context, cmd PlaceOrderCmd) (string, error) {
		agg := &OrderAggregate{ID: "ord_101"}
		agg.Place(cmd.UserID)
		if err := agg.Commit(ctx, bus); err != nil {
			return "", err
		}
		return agg.ID, nil
	})

	// Register 1-to-1 typed Query handler
	cqrs.RegisterQuery(queries, func(ctx context.Context, q GetOrderQuery) (map[string]any, error) {
		return map[string]any{"id": q.OrderID, "status": "placed"}, nil
	})

	// Reactive Saga: domain event triggers a follow-up command
	cqrs.OnSaga(sagas, "order.placed", func(ctx context.Context, evt OrderPlacedEvt, cb *cqrs.CommandBus) error {
		// Dispatch follow-up fulfillment or billing command via cqrs.Execute(...)
		return nil
	})
}

// Execute from a controller:
// orderID, err := cqrs.Execute[PlaceOrderCmd, string](ctx.Context(), cmds, PlaceOrderCmd{UserID: "u1", Amount: 4900})
// view, err := cqrs.Ask[GetOrderQuery, map[string]any](ctx.Context(), queries, GetOrderQuery{OrderID: orderID})
```

Register `cqrs.Module()` (alongside `events.Module()`) to provide `*cqrs.CommandBus`, `*cqrs.QueryBus`, and `*cqrs.SagaBus` globally. Both buses support `.Use(...)` middleware for logging, tracing, or transactions.

---

## 5. Feature Flags (`flags/`)

Package `github.com/nuulabhq/goforest/flags` is Forest's Laravel Pennant equivalent with deterministic FNV-1a percentage rollouts, allow/deny lists, custom resolvers, and route guards.

### Precedence Order

`Manager.Active(ctx, key, subj)` evaluates in strict order:
1. `DenyKeys` (always `false`)
2. `AllowKeys` (always `true`)
3. Custom `Resolver(ctx, subj)`
4. `RolloutPct` (`fnv32a(flagKey + ":" + subjectKey) % 100 < RolloutPct`)
5. Global `Enabled` fallback

```go
mgr := flags.NewManager(flags.NewMemoryStore()) // or flags.NewRedisStore(rdb)

_ = mgr.Define(ctx, flags.Rule{
	Key:        "new-checkout",
	Enabled:    false,
	RolloutPct: 25,
	AllowKeys:  []string{"tenant:beta"},
	DenyKeys:   []string{"tenant:legacy"},
	Resolver: func(ctx context.Context, subj flags.Subject) (bool, error) {
		if plan, _ := subj.Attributes["plan"].(string); plan == "enterprise" {
			return true, nil
		}
		return false, nil
	},
})

// Gate any HTTP route with flags.Guard (returns 404 when inactive)
r.POST("/checkout/v2", handler).Guards(
	flags.Guard("new-checkout", func(ctx *forest.Ctx) flags.Subject {
		return flags.Subject{
			Key:        "tenant:" + ctx.Header("X-Tenant-ID"),
			Attributes: map[string]any{"plan": ctx.Header("X-Plan")},
		}
	}),
)
```

Register `flags.Module(mgr)` to inject `*flags.Manager` globally.

---

## 6. Localization (`i18n/`)

Package `github.com/nuulabhq/goforest/i18n` supports nested JSON/YAML bundles loaded from `embed.FS`, `Accept-Language` q-value negotiation, `{var}` / `:var` interpolation, and Laravel-style pluralization.

```go
//go:embed locales/*
var localeFS embed.FS

bundle := i18n.NewBundle("en")
_ = bundle.LoadFS(localeFS) // loads en.json, es.yaml, fr.yml, etc.

// Or register maps programmatically:
bundle.AddLocale("en", map[string]any{
	"welcome": "Hello, {name}!",
	"tickets": "no tickets|1 ticket|:count tickets",
})

// Register module and middleware:
// app := forest.New([]*forest.Module{ i18n.Module(bundle), ... })
// app.Use(bundle.Middleware())

// Inside any handler:
msg := i18n.T(ctx, "welcome", map[string]any{"name": "Grace"})
cnt := i18n.TN(ctx, "tickets", 5) // "5 tickets"
```

`bundle.Middleware()` resolves the locale from: (1) `?lang=` query parameter, (2) `locale` cookie, (3) `Accept-Language` header sorted by q-value, (4) fallback locale. It also falls back automatically from regional tags (`en-US` -> `en` -> fallback).

---

## 7. Typed Configuration (`config/`)

Package `github.com/nuulabhq/goforest/config` loads YAML/JSON files, `.env` files (with `${VAR:-default}` expansion), and process environment variables into validated Go structs.

**Precedence**: Process Env > `.env` files > YAML/JSON files > struct `default:"..."` tags.

```go
type AppConfig struct {
	Port        int           `env:"PORT" default:"8080"`
	DatabaseURL string        `env:"DATABASE_URL" required:"true"`
	Debug       bool          `env:"DEBUG" default:"false"`
	Timeout     time.Duration `env:"HTTP_TIMEOUT" default:"15s"`
	Origins     []string      `env:"CORS_ORIGINS" default:"http://localhost:3000"`
}

type DBConfig struct {
	Host string `env:"HOST" default:"localhost"`
	Port int    `env:"PORT" default:"5432"`
}

app := forest.New([]*forest.Module{
	config.Module[AppConfig](config.Options{
		Files:    []string{"config.yaml"},
		EnvFiles: []string{".env"},
	}),
	// Namespaced config: reads DB_HOST, DB_PORT
	config.RegisterAs[DBConfig]("db"),
	// Conditionally mount a module when ENABLE_METRICS=true
	config.ConditionalModule("ENABLE_METRICS", "true", metrics.Module(nil)),
})
```

---

## 8. Task Scheduling (`schedule/`)

Package `github.com/nuulabhq/goforest/schedule` is a general-purpose `@nestjs/schedule` task scheduler with cron expressions, fixed intervals, one-shot timeouts, overlap protection, runtime controls, and automatic tracing spans.

```go
schedMod := schedule.Module(func(s *schedule.Scheduler) error {
	if err := s.Cron("nightly-cleanup", "0 2 * * *", cleanupFn, schedule.WithoutOverlapping()); err != nil {
		return err
	}
	if err := s.Every("heartbeat", 30*time.Second, heartbeatFn, schedule.WithoutOverlapping()); err != nil {
		return err
	}
	return s.After("warmup", 5*time.Second, warmupCacheFn)
})
```

`schedule.Module` starts the scheduler on `OnAppBootstrap` and drains running tasks gracefully on `OnModuleDestroy`. Inject `*schedule.Scheduler` anywhere to call `Pause(name)`, `Resume(name)`, `RunNow(ctx, name)`, `Remove(name)`, or `List()`.

---

## 9. Injectable HTTP Client (`httpclient/`)

Package `github.com/nuulabhq/goforest/httpclient` provides generic typed JSON calls (`Get`, `Post`, `Put`, `Patch`, `Delete`, `DoJSON`) with exponential backoff retries on network/429/5xx errors, request/response interceptors, and automatic W3C `traceparent` propagation.

```go
// Register in forest.New:
httpMod := httpclient.Module(httpclient.Config{
	BaseURL:   "https://api.partner.example.com",
	Timeout:   10 * time.Second,
	Retries:   3,
	RetryWait: 150 * time.Millisecond,
	DefaultHeaders: map[string]string{
		"X-Client": "forest-app",
	},
})

// Inject *httpclient.Client into any service:
type UserDTO struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

res, err := httpclient.Get[UserDTO](ctx, client, "/v1/users/42",
	httpclient.WithBearer(apiToken),
	httpclient.WithQuery("expand", "roles"),
)
```

Non-2xx responses return `*httpclient.StatusError` containing `Status`, `Body`, and `URL`.

---

## 10. In-Process Events (`events/`)

Package `github.com/nuulabhq/goforest/events` provides a lightweight, concurrency-safe typed Pub/Sub bus supporting exact topics (`"user.created"`), prefix wildcards (`"user.*"`), and global wildcards (`"*"`).

```go
// Register events.Module() in forest.New(...)

// Type-safe synchronous listener
unsub := events.OnTyped(bus, "user.created", func(ctx context.Context, evt UserCreated) error {
	return sendWelcomeEmail(ctx, evt.Email)
})
defer unsub()

// Tracked asynchronous listener (drained automatically on OnModuleDestroy)
bus.OnAsync("user.*", func(ctx context.Context, evt events.Event) error {
	return recordAuditLog(ctx, evt.Topic, evt.Payload)
})

// Emit an event
if err := bus.Emit(ctx, "user.created", UserCreated{ID: "u_1", Email: "ada@example.com"}); err != nil {
	return err
}
```

---

**Previous**: [WebSockets, SSE & Webhooks](08-realtime-webhooks.md) · **Next**: [AI SDK, RAG, Workflows & MCP](10-ai-workflows-mcp.md)
