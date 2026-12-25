# WebSockets, SSE & Webhooks

Choose the connection based on who initiates an update. A browser can subscribe to server-sent events for a live status page. A chat room needs a WebSocket because both peers send messages. A warehouse integration can deliver a webhook without keeping a browser or socket open.

For a simple status page, mount an event stream on an existing router. The report source supplies one channel per subscriber and closes it when its context ends.

```go
package example

import (
	"context"
	"time"

	"github.com/nuulabhq/goforest"
)

func MountFeed(r *forest.Router, subscribe func(context.Context) <-chan forest.SSEEvent) {
	r.GET("/feed", func(c *forest.Ctx) error {
		stream, err := c.SSE()
		if err != nil {
			return err
		}
		ctx, cancel := context.WithCancel(c.Context())
		defer cancel()
		return stream.StreamChannel(ctx, subscribe(ctx), 15*time.Second)
	})
}
```

Call `MountFeed(app.Router(), feed.Subscribe)` during startup. Send `forest.SSEEvent{Event: "report", Data: "bridge open"}` from the producer. Run `curl -N http://127.0.0.1:8080/feed` to see events as they arrive. Each connection receives a keepalive comment every 15 seconds. For reconnection after a lost network link, [resume with an event ID](/docs/realtime-webhooks/server-sent-events).

## 1. WebSockets

[Test a real WebSocket handshake](/docs/realtime-webhooks/websockets).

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

	room := ctx.QueryDefault("room", "lobby")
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
	"strings"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
)

type SendMessageDTO struct {
	Room string `json:"room" validate:"required"`
	Body string `json:"body" validate:"required,min=1,max=2000"`
}

func NewChatGateway() *forest.WSGateway {
	gw := forest.NewWSGateway(
		forest.WithWSOnConnect(func(client *forest.WSClient) {
			// The HTTP guard authenticated the upgrade request.
			if p, ok := auth.PrincipalFromCtx(client.Ctx); ok && p.Subject != "" {
				client.Set("user_id", p.Subject)
			}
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
			if room == "presence-room:42" {
				return map[string]any{"status": "online"}, true
			}
			return nil, false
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
		if req.Room != "presence-room:42" {
			return nil, forest.Forbidden("unknown publishing room")
		}
		uid, _ := client.Get("user_id")
		gw.To(req.Room).Emit("chat:message", map[string]any{
			"from": uid,
			"body": req.Body,
		})
		return map[string]any{"accepted": true}, nil
	})

	return gw
}
```

Mount the gateway on a guarded GET route. This example assumes every authenticated user may publish to a single shared room. For private teams, check membership in both the channel authorization callback and the custom event handler. Built-in control events run before custom guards.

```go
gw := NewChatGateway()
r.GET("/ws", gw.Handler()).Guards(auth.JWTGuard(tokens))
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

[Follow a stream of server-sent events](/docs/realtime-webhooks/server-sent-events).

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

[Verify a webhook delivery](/docs/realtime-webhooks/inbound-webhooks).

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

func RegisterWebhookRoutes(r *forest.Router, secrets []string, githubSecret string) {
	dedupe := webhook.NewMemoryDedupeStore()

	verifyCfg := webhook.VerifyConfig{
		Secrets:   secrets,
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
			Secrets:         []string{githubSecret},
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

For a fixed mapping from paths to jobs, [webhook.Module](/reference/webhook#Module) mounts `POST /webhooks/*hook` at the root of the application. The job action needs a registered `queue.Queue`. The workflow action needs a registered `*workflow.Engine` with the target workflow definition. Add configuration during module initialization so no request arrives before its action is available.

```go
hooks := webhook.Module(secret).OnInit(func(_ context.Context, c *forest.Container) error {
	h, err := forest.Resolve[*webhook.WebhookHandler](c)
	if err != nil { return err }
	h.RegisterJobWebhook("/orders", "order.sync")
	h.RegisterWorkflowWebhook("/onboarding", "customer-onboarding")
	return nil
})
```

Include `hooks` in the root modules. A POST to `/webhooks/orders` now queues `order.sync`. With a configured secret this module checks `X-Webhook-Signature`. For Standard Webhooks headers or retry-aware deduplication, use the explicit interceptor route instead. Give the two approaches separate mount paths.

---

## 4. Outbound `webhook.Dispatcher`

[Dispatch a webhook to a local receiver](/docs/realtime-webhooks/outbound-webhooks).

`webhook.Dispatcher` delivers signed webhooks to customer endpoints with:

- **Dual headers**: Standard Webhooks (`webhook-id`, `webhook-timestamp`, `webhook-signature: v1,<base64>`) plus `X-Webhook-Signature: sha256=<hex>` and `X-Webhook-Event`.
- **Smart exponential backoff retries**: Retries on network errors, HTTP `429`, and `5xx` responses; stops immediately on non-429 `4xx` client errors.
- **Bounded audit log**: Keeps the latest `MaxHistory` (default `500`) `DeliveryRecord` entries queryable via `dispatcher.History()`.

```go
dispatcher := webhook.NewDispatcher(webhook.DispatcherConfig{
	Secret:       receiverSecret,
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
	if rec != nil {
		log.Printf("delivery %s failed after %d attempts", rec.ID, rec.Attempts)
	}
	return err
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
4. **Check private joins and custom events separately.** A `private-*` or `presence-*` join requires channel authorization. A custom event handler must still decide where a caller can publish. Keep sensitive information out of presence data.
5. Choose an SSE keepalive interval below the idle timeout of your proxy and check that events arrive promptly through the deployed gateway.
