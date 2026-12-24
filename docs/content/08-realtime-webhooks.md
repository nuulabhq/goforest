# WebSockets, SSE & Webhooks

Forest ships 100% pure-Go realtime and webhook primitives with zero third-party WebSocket or webhook dependencies:

- **WebSockets (`forest.WSConn`, `forest.WSHub`, `forest.WSGateway`)** — RFC 6455 connections, room broadcast hubs, typed event handlers, per-message guards, `private-*` / `presence-*` channel authorization, and multi-node horizontal adapters.
- **Server-Sent Events (`ctx.SSE`)** — Structured `SSEEvent` frames, `Last-Event-ID` resume headers, keepalive comments, and channel streaming via `StreamChannel`.
- **Inbound Webhooks (`forest.RawBody`, `webhook.VerifyGuard`, `webhook.VerifyInterceptor`)** — Standard Webhooks v1 & GitHub/generic HMAC-SHA256 verification, clock-skew replay protection, zero-downtime secret rotation, and delivery deduplication.
- **Outbound Webhooks (`webhook.Dispatcher`)** — Dual-signed delivery (`webhook-signature` + `X-Webhook-Signature`), exponential backoff retries on network/429/5xx failures, and bounded audit history.

---

## 1. WebSockets

Forest gives you three levels of WebSocket abstraction, all built on its pure-Go RFC 6455 implementation:

| Layer | Type | Best For |
| --- | --- | --- |
| Low-level | `forest.WSConn` | Custom binary/text framing, manual read loops |
| Broadcast hub | `forest.WSHub` | Lightweight fan-out & room broadcasting |
| Full gateway | `forest.WSGateway` | NestJS `@WebSocketGateway` + Laravel Reverb channels: event routing, `OnTyped` validation, `WSGuard`, `private-*`/`presence-*` auth, `WSAdapter` |

### Low-Level `WSConn` & `WSHub`

Upgrade any route handler with `ctx.UpgradeWebSocket()` and optionally register connections into a `forest.WSHub`:

```go
hub := forest.NewWSHub()

r.GET("/ws/raw", func(ctx *forest.Ctx) error {
	conn, err := ctx.UpgradeWebSocket()
	if err != nil {
		return err
	}
	defer conn.Close()

	hub.Add(conn)
	defer hub.Remove(conn)

	room := ctx.Query("room", "lobby")
	hub.Join(conn, room)

	for {
		op, payload, err := conn.ReadMessage()
		if err != nil {
			return nil
		}
		if op == forest.WSText {
			_ = hub.EmitRoomJSON(room, map[string]any{
				"room": room,
				"text": string(payload),
			})
		}
	}
})
```

`WSConn.ReadMessage()` automatically responds to RFC 6455 `WSPing` frames with `WSPong`, handles `WSClose` cleanly, and enforces a 16 MB max frame guard. Use `WriteText`, `WriteJSON`, or `WriteFrame` for server-to-client writes (all mutex-protected for concurrent writers).

### Structured `WSGateway`

`WSGateway` speaks a structured JSON envelope (`WSMessage` inbound, `WSReply` outbound) with built-in `join`, `leave`, and `presence` controls, typed handlers, guards, and room-scoped emitters:

```go
package chat

import (
	"fmt"
	"strings"

	"github.com/nuulabhq/goforest"
)

type SendMessageDTO struct {
	Room string `json:"room" validate:"required"`
	Body string `json:"body" validate:"required,min=1,max=2000"`
}

func NewChatGateway() *forest.WSGateway {
	gw := forest.NewWSGateway(
		forest.WithWSOnConnect(func(client *forest.WSClient) {
			// Inspect HTTP upgrade headers/query via client.Ctx
			userID := client.Ctx.Query("user_id", "guest")
			client.Set("user_id", userID)
		}),
		forest.WithWSOnDisconnect(func(client *forest.WSClient) {
			// Automatically leaves all joined rooms and emits presence:leave
		}),
		forest.WithWSChannelAuth(func(client *forest.WSClient, room string) (any, bool) {
			uid, _ := client.Get("user_id")
			userID, _ := uid.(string)
			if userID == "" || userID == "guest" {
				return nil, false
			}
			// Authorize private-user:<id> strictly for the owner
			if strings.HasPrefix(room, "private-user:") {
				return nil, room == "private-user:"+userID
			}
			// Return presence metadata for presence-* rooms
			if strings.HasPrefix(room, "presence-") {
				return map[string]any{"user_id": userID, "status": "online"}, true
			}
			return nil, true
		}),
	)

	// Gateway-wide guard executed before every custom event
	requireAuth := forest.WSGuard(func(client *forest.WSClient, _ forest.WSMessage) error {
		if uid, ok := client.Get("user_id"); !ok || uid == "guest" {
			return forest.Unauthorized("authentication required")
		}
		return nil
	})
	gw.Guards(requireAuth)

	// Untyped event handler (NestJS @SubscribeMessage)
	gw.On("ping", func(client *forest.WSClient, _ forest.WSMessage) (any, error) {
		return map[string]any{"pong": true, "client_id": client.ID}, nil
	})

	// Typed + validated event handler
	forest.OnTyped(gw, "chat:send", func(client *forest.WSClient, req SendMessageDTO) (any, error) {
		uid, _ := client.Get("user_id")
		gw.To(req.Room).Emit("chat:message", map[string]any{
			"from": uid,
			"body": req.Body,
		})
		return map[string]any{"delivered": true}, nil
	})

	return gw
}
```

Mount the gateway on any `GET` route via `gw.Handler()`:

```go
r.GET("/ws", gw.Handler())
```

### Built-In Client Protocol & Channels

Clients exchange JSON frames matching `forest.WSMessage`:

```json
{"event": "join", "room": "presence-room:42", "ack_id": "req-1"}
{"event": "chat:send", "ack_id": "req-2", "data": {"room": "presence-room:42", "body": "Hello team!"}}
{"event": "presence", "room": "presence-room:42", "ack_id": "req-3"}
{"event": "leave", "room": "presence-room:42", "ack_id": "req-4"}
```

| Room Prefix | Behavior |
| --- | --- |
| Public (any other name) | Open to any connected client via `join` |
| `private-*` | Requires `WithWSChannelAuth` to return `allowed = true`; otherwise returns `403 Forbidden` error frame |
| `presence-*` | Requires `WithWSChannelAuth`; tracks `PresenceMember{ClientID, Info}`, broadcasts `presence:join` / `presence:leave` automatically, and answers `presence` queries & `gw.Presence(room)` |

### Multi-Node Scaling with `WSAdapter`

To broadcast across multiple application replicas (e.g., via Redis Pub/Sub), implement `forest.WSAdapter`:

```go
type WSAdapter interface {
	Publish(ctx context.Context, room, event string, data any) error
	Subscribe(ctx context.Context, deliver func(room, event string, data any)) error
}
```

Attach it with `forest.WithWSAdapter(adapter)` and start its subscription loop during bootstrap via `gw.StartAdapter(ctx)`. When configured, `gw.To(room).Emit(...)` and `gw.Broadcast(...)` publish through the adapter instead of delivering only locally.

---

## 2. Server-Sent Events (SSE)

SSE provides lightweight, unidirectional server-to-client streaming over standard HTTP/1.1 or HTTP/2 — ideal for AI token streams, live order tracking, and log tails.

### Upgrading a Route with `ctx.SSE()`

`ctx.SSE()` sets `Content-Type: text/event-stream; charset=utf-8`, `Cache-Control: no-cache, no-transform`, `Connection: keep-alive`, and `X-Accel-Buffering: no` (disabling Nginx proxy buffering), then flushes headers immediately.

```go
r.GET("/events/stream", func(ctx *forest.Ctx) error {
	// Read browser/client reconnect cursor
	lastID := ctx.LastEventID()

	stream, err := ctx.SSE()
	if err != nil {
		return err
	}

	// Send an initial structured event with ID and client reconnect retry hint
	_ = stream.SendEvent(forest.SSEEvent{
		ID:    "evt-100",
		Event: "connected",
		Data:  fmt.Sprintf(`{"resumed_from":%q}`, lastID),
		Retry: 3 * time.Second,
	})

	// Stream events from a Go channel with automatic 15s keepalive comments
	ch := make(chan forest.SSEEvent, 16)
	go produceEvents(ctx.Context(), lastID, ch)

	return stream.StreamChannel(ctx.Context(), ch, 15*time.Second)
})
```

### `SSEStream` Methods

| Method | Purpose |
| --- | --- |
| `SendEvent(ev forest.SSEEvent)` | Writes full frame with optional `ID`, `Event`, `Retry` (ms), and multiline `Data` |
| `Send(event, data string)` | Writes a named event with plain string data |
| `SendJSON(event string, v any)` | Marshals `v` as JSON and sends it as a named event |
| `Comment(text string)` | Writes `: <text>\n\n` keepalive comment line |
| `StreamChannel(ctx, ch, keepAlive...)` | Forwards `<-chan forest.SSEEvent` until closed or `ctx.Done()`, emitting `: keepalive` periodically |

> **Tip**: Always honor `ctx.Context().Done()` inside background producers so client disconnects immediately stop goroutines and release resources.

---

## 3. Inbound Webhooks

Validating webhook HMAC signatures requires the **exact raw request bytes** before JSON decoding alters whitespace or key ordering.

### Capturing Raw Bytes with `forest.RawBody`

Attach `forest.RawBody(maxBytes...)` middleware (default cap: 5 MB) to buffer the unmodified body into `ctx.RawBody()` while restoring `req.Body` so typed `forest.Handle[Req, Res]` handlers continue to bind JSON normally:

```go
r.POST("/webhooks/billing", forest.Handle(func(ctx *forest.Ctx, ev BillingEvent) (map[string]any, error) {
	rawLen := len(ctx.RawBody())
	return map[string]any{"received": ev.Type, "bytes": rawLen}, nil
})).Use(forest.RawBody(1 << 20))
```

### Signature Verification: `VerifyGuard` & `VerifyInterceptor`

Package `github.com/nuulabhq/goforest/webhook` supports both:

1. **Standard Webhooks v1** (`webhook-id`, `webhook-timestamp`, `webhook-signature` with `v1,<base64>` signatures and `whsec_` base64-encoded secrets) with configurable timestamp replay tolerance (default `5m`).
2. **GitHub & Generic HMAC-SHA256** (`X-Hub-Signature-256`, `X-Webhook-Signature`, `X-Signature-256`, or a custom `SignatureHeader`) with `sha256=<hex>` constant-time verification.

Both `VerifyGuard` and `VerifyInterceptor` accept multiple `Secrets` for zero-downtime secret rotation and an optional `DedupeStore` (`webhook.NewMemoryDedupeStore()`) to reject duplicate deliveries (`409 Conflict`).

```go
package billing

import (
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/webhook"
)

type InvoiceEvent struct {
	Type      string `json:"type" validate:"required"`
	InvoiceID string `json:"invoice_id" validate:"required"`
}

func RegisterWebhookRoutes(r *forest.Router) {
	dedupe := webhook.NewMemoryDedupeStore()

	verifyCfg := webhook.VerifyConfig{
		Secrets:   []string{"whsec_Y3VycmVudC1zZWNyZXQ=", "whsec_cHJldmlvdXMtc2VjcmV0"},
		Tolerance: 5 * time.Minute,
		Dedupe:    dedupe,
		DedupeTTL: 15 * time.Minute,
	}

	// Prefer VerifyInterceptor when downstream failures should be retryable:
	// if the handler returns an error, the delivery ID is automatically forgotten
	// from DedupeStore so the upstream sender can retry safely.
	r.POST("/webhooks/stripe-like", forest.Handle(func(ctx *forest.Ctx, ev InvoiceEvent) (map[string]any, error) {
		deliveryID, _ := forest.GetAs[string](ctx, "webhook_id")
		return map[string]any{"delivery_id": deliveryID, "invoice": ev.InvoiceID}, nil
	})).
		Use(forest.RawBody()).
		Interceptors(webhook.VerifyInterceptor(verifyCfg))

	// Or attach VerifyGuard directly for simple guard-only checks:
	r.POST("/webhooks/github", forest.Handle(func(ctx *forest.Ctx, payload map[string]any) (map[string]any, error) {
		return map[string]any{"ok": true}, nil
	})).
		Use(forest.RawBody()).
		Guards(webhook.VerifyGuard(webhook.VerifyConfig{
			Secrets:         []string{"gh-webhook-secret"},
			SignatureHeader: "X-Hub-Signature-256",
			Dedupe:          dedupe,
		}))
}
```

| Helper | Behavior on Handler Error |
| --- | --- |
| `webhook.VerifyGuard(cfg)` | Marks delivery ID as seen before handler runs |
| `webhook.VerifyInterceptor(cfg)` | Calls `cfg.Dedupe.Forget(id)` if downstream handler returns an error, allowing safe upstream 5xx retries |

### Triggering Jobs & Workflows Directly (`webhook.Module`)

If you want incoming webhooks to enqueue background jobs or start durable workflows automatically, mount `webhook.Module(secret)` and register routes on `*webhook.WebhookHandler`:

```go
h.RegisterJobWebhook("/orders", "order.sync")
h.RegisterWorkflowWebhook("/onboarding", "customer-onboarding")
```

---

## 4. Outbound `webhook.Dispatcher`

`webhook.Dispatcher` delivers signed webhooks to customer endpoints with:

- **Dual headers**: Standard Webhooks (`webhook-id`, `webhook-timestamp`, `webhook-signature: v1,<base64>`) plus `X-Webhook-Signature: sha256=<hex>` and `X-Webhook-Event`.
- **Smart exponential backoff retries**: Retries on network errors, HTTP `429`, and `5xx` responses; stops immediately on non-429 `4xx` client errors.
- **Bounded audit log**: Keeps the latest `MaxHistory` (default `500`) `DeliveryRecord` entries queryable via `dispatcher.History()`.

```go
dispatcher := webhook.NewDispatcher(webhook.DispatcherConfig{
	Secret:       "whsec_c3VwZXItc2VjcmV0LWtleQ==",
	MaxRetries:   3,
	InitialDelay: 250 * time.Millisecond,
	Timeout:      10 * time.Second,
	MaxHistory:   1000,
})

rec, err := dispatcher.Dispatch(ctx, webhook.OutgoingWebhook{
	URL:   "https://customer.example.com/hooks/forest",
	Event: "ticket.resolved",
	Payload: map[string]any{
		"ticket_id": 42,
		"status":    "resolved",
	},
})
if err != nil {
	// rec.Attempts, rec.StatusCode, and rec.Error capture failure details
	log.Printf("delivery %s failed after %d attempts: %v", rec.ID, rec.Attempts, err)
}

// Inspect recent deliveries for customer dashboards or debugging
recent := dispatcher.History()
```

### Signing Helpers for Tests & Custom Senders

Use `webhook.SignStandard(secret, msgID, ts, body)` and `webhook.SignHMAC(secret, body)` to generate deterministic signatures in unit and E2E tests.

---

## Best Practices

1. **Always register `forest.RawBody()`** ahead of webhook routes (or let `VerifyGuard` buffer up to `MaxBodyBytes`) so JSON decoders never mutate the signed payload bytes.
2. **Use `VerifyInterceptor` over `VerifyGuard`** whenever deduplication is enabled so transient 5xx handler failures can be retried cleanly.
3. **Rotate secrets with zero downtime** by placing both the new and previous signing secrets in `VerifyConfig.Secrets`.
4. **Use `private-*` / `presence-*` prefixes** on `WSGateway` rooms so Forest enforces `WSChannelAuth` by default — rooms without a registered `WSChannelAuth` callback fail closed with `403 Forbidden`.
5. **Pass a keepalive duration to `SSEStream.StreamChannel`** (`15*time.Second`–`30*time.Second`) so load balancers and reverse proxies do not close idle streams.

---

**Previous**: [Microservices (TCP / gRPC / Redis)](07-microservices.md) · **Next**: [Storage, Mail, Notify, CQRS, Flags & i18n](09-batteries-ecosystem.md)
