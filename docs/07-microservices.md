# Microservices (Memory / TCP / Redis / gRPC)

Forest's `github.com/nuulabhq/goforest/microservice` package provides a pure-Go equivalent of `@nestjs/microservices`: **type-safe Request–Response RPC** (`Handle`/`Send`) and **wildcard Event-Based Pub/Sub** (`OnEvent`/`Emit`) running identically over four pluggable transports, with automatic DTO validation, structured error translation, guards, interceptors, and W3C distributed tracing.

---

## Core Communication Patterns

### Request–Response RPC (`Handle[Req, Res]` & `Send[Req, Res]`)

Register typed RPC handlers on a `*microservice.Server`. Incoming JSON payloads are automatically unmarshaled into `Req` and validated with `forest.Validate(&req)`:

```go
type ChargeReq struct {
	OrderID     string `json:"order_id" validate:"required"`
	AmountCents int64  `json:"amount_cents" validate:"required,gt=0"`
}

type ChargeRes struct {
	ReceiptID string `json:"receipt_id"`
	Status    string `json:"status"`
}

// Server side:
microservice.Handle(srv, "billing.charge", func(ctx *microservice.MessageContext, req ChargeReq) (ChargeRes, error) {
	idempotencyKey := ctx.Header("X-Idempotency-Key")
	receiptID, err := billingSvc.Charge(ctx.Context(), req.OrderID, req.AmountCents, idempotencyKey)
	if err != nil {
		return ChargeRes{}, err
	}
	return ChargeRes{ReceiptID: receiptID, Status: "paid"}, nil
})

// Client side:
res, err := microservice.Send[ChargeReq, ChargeRes](
	ctx, client, "billing.charge",
	ChargeReq{OrderID: "ord_123", AmountCents: 4900},
	microservice.WithHeader("X-Idempotency-Key", "idem_ord_123"),
	microservice.WithTimeout(3*time.Second),
	microservice.WithRetries(2),
)
```

### Event-Based Wildcard Pub/Sub (`OnEvent[Evt]` & `Emit`)

Publish fire-and-forget asynchronous domain events with `client.Emit` and subscribe to exact topics (`"order.paid"`), prefix wildcards (`"order.*"`), or all events (`"*"`):

```go
type OrderPaidEvt struct {
	OrderID string `json:"order_id"`
	UserID  string `json:"user_id"`
}

// Subscribe to a specific event:
microservice.OnEvent(srv, "order.paid", func(ctx *microservice.MessageContext, evt OrderPaidEvt) error {
	return fulfillmentSvc.ScheduleShipment(ctx.Context(), evt.OrderID)
})

// Wildcard audit subscriber matching "order.created", "order.paid", "order.cancelled", etc.:
microservice.OnEvent(srv, "order.*", func(ctx *microservice.MessageContext, evt map[string]any) error {
	slog.Info("order event observed", "topic", ctx.Pattern(), "message_id", ctx.MessageID())
	return nil
})

// Emit from any service:
err := client.Emit(ctx, "order.paid", OrderPaidEvt{OrderID: "ord_123", UserID: "usr_42"})
```

---

## The 4 Pluggable Transports

Swap transports without changing a single handler or call site:

| Transport | Server Constructor | Client Constructor | Wire Protocol & Best Fit |
| --- | --- | --- | --- |
| **In-Memory** | `microservice.NewMemoryTransport()` | `mem.Client()` | In-process goroutines; ideal for unit/integration tests and modular monoliths |
| **Multiplexed TCP** | `microservice.NewTCPServer(":9000")` | `microservice.NewTCPClient("127.0.0.1:9000")` | 4-byte length-prefixed JSON frames over persistent multiplexed TCP with auto-reconnect |
| **Redis Pub/Sub** | `microservice.NewRedisServer(cfg)` | `microservice.NewRedisClient(cfg)` | Redis `PSubscribe`/`Publish` fan-out across service replicas (`forest:ms:req:*`, `forest:ms:evt:*`) |
| **Zero-Codegen gRPC** | `microservice.NewGRPCServer(":9090")` | `microservice.NewGRPCClient("127.0.0.1:9090")` | Real HTTP/2 gRPC with built-in JSON codec (`forest_json`) — no `.proto` or `protoc` required |

### Transport Examples

```go
// 1. In-Memory (modular monolith or fast test suite)
mem := microservice.NewMemoryTransport()
srv := microservice.NewServer(mem)
client := microservice.NewClient(mem.Client())

// 2. Multiplexed TCP (concurrent requests over one persistent connection)
tcpSrv := microservice.NewTCPServer(":9000")
tcpClient := microservice.NewClient(microservice.NewTCPClient("127.0.0.1:9000"))

// 3. Redis Pub/Sub
redisCfg := microservice.RedisConfig{Address: "localhost:6379", Namespace: "acme:ms"}
redisSrv := microservice.NewRedisServer(redisCfg)
redisClient := microservice.NewClient(microservice.NewRedisClient(redisCfg))

// 4. Zero-Codegen HTTP/2 gRPC (accepts standard grpc.ServerOption / grpc.DialOption for TLS/mTLS)
grpcSrv := microservice.NewGRPCServer(":9090")
grpcTr, err := microservice.NewGRPCClient("127.0.0.1:9090")
grpcClient := microservice.NewClient(grpcTr, microservice.WithDefaultTimeout(5*time.Second))
```

---

## Hybrid Apps & DI Integration

Run HTTP controllers, GraphQL, and a microservice server inside the same Forest application using `microservice.Module` (equivalent to NestJS `app.connectMicroservice()`). Handlers implement `microservice.Handler` (`Register(s *microservice.Server)`) and are auto-wired through Forest's DI container:

```go
type BillingHandler struct {
	svc *BillingService
}

func NewBillingHandler(svc *BillingService) *BillingHandler {
	return &BillingHandler{svc: svc}
}

func (h *BillingHandler) Register(s *microservice.Server) {
	microservice.Handle(s, "billing.charge", h.Charge)
	microservice.OnEvent(s, "order.*", h.AuditOrderEvent)
}

// Hybrid server exposing HTTP on :8080 and TCP RPC on :9000:
app := forest.New([]*forest.Module{
	billingDomainModule,
	microservice.Module(microservice.ModuleOptions{
		Transport: microservice.NewTCPServer(":9000"),
		Handlers:  []any{NewBillingHandler},
	}),
})
```

The microservice server automatically starts on `OnAppBootstrap` and drains gracefully on `OnModuleDestroy`.

### Injecting Clients (`ClientModule` & `ClientsModule`)

Use `ClientModule` for a single default `*microservice.Client`, or `ClientsModule` to inject a named `*microservice.ClientRegistry` across an API gateway:

```go
// Single client:
app := forest.New([]*forest.Module{
	microservice.ClientModule(billingClient),
	gatewayModule, // controllers can accept *microservice.Client directly
})

// Multiple named clients (NestJS ClientsModule.register style):
app := forest.New([]*forest.Module{
	microservice.ClientsModule(map[string]*microservice.Client{
		"BILLING":   billingClient,
		"INVENTORY": inventoryClient,
	}),
	gatewayModule, // inject *microservice.ClientRegistry, then call reg.MustGet("BILLING")
})
```

---

## `RPCError` ↔ `HTTPError` Translation

When a microservice handler returns a `*forest.HTTPError` (such as `forest.NotFound(...)`, `forest.Conflict(...)`, or `forest.ValidationErrors`), Forest automatically serializes it into a structured `*microservice.RPCError{Status, Code, Message, Details}` over the wire.

On an HTTP or GraphQL gateway, convert any `*microservice.RPCError` back into a `*forest.HTTPError` with `.ToHTTPError()` so exact `404`/`409`/`422` semantics propagate end-to-end:

```go
res, err := microservice.Send[ChargeReq, ChargeRes](ctx.Context(), billingClient, "billing.charge", req)
if err != nil {
	var rpcErr *microservice.RPCError
	if errors.As(err, &rpcErr) {
		return ChargeRes{}, rpcErr.ToHTTPError()
	}
	return ChargeRes{}, forest.ServiceUnavailable("billing service unavailable").WithCause(err)
}
```

---

## Microservice Guards & Interceptors

Microservices mirror Forest's HTTP pipeline with `microservice.Guard` and `microservice.Interceptor` operating on `*microservice.MessageContext` (which provides `Context()`, `Pattern()`, `Kind()`, `MessageID()`, `Header(key)`, and a per-message child `Container()`):

```go
// Service-to-service shared-token guard:
internalAuthGuard := microservice.GuardFunc(func(ctx *microservice.MessageContext) (bool, error) {
	if !auth.ConstantTimeEqual(ctx.Header("X-Service-Token"), expectedToken) {
		return false, forest.Unauthorized("invalid service token")
	}
	return true, nil
})

// Timing & logging interceptor:
rpcLogger := microservice.InterceptorFunc(func(
	ctx *microservice.MessageContext,
	payload json.RawMessage,
	next microservice.HandlerFunc,
) (any, error) {
	start := time.Now()
	res, err := next(ctx, payload)
	slog.Info("rpc handled", "pattern", ctx.Pattern(), "kind", ctx.Kind(), "ms", time.Since(start).Milliseconds(), "err", err)
	return res, err
})

// Register server-wide:
srv.UseGuards(internalAuthGuard)
srv.UseInterceptors(rpcLogger)

// Or per pattern:
microservice.Handle(srv, "billing.refund", h.Refund,
	microservice.WithGuards(adminServiceGuard),
	microservice.WithInterceptors(auditInterceptor),
)
```

---

## Cross-Service W3C `traceparent` Tracing

Distributed tracing works automatically across HTTP gateways and downstream microservices with zero manual header wiring:

1. `microservice.Send` and `client.Emit` start an `rpc.client <pattern>` / `rpc.emit <pattern>` span and inject the W3C `traceparent` header into `Envelope.Headers` via `trace.Inject(ctx, headers)`.
2. `Server.Dispatch` reads `Envelope.Headers[trace.TraceParentKey]`, parses the parent trace/span IDs via `trace.ParseTraceParent`, and starts a linked child span (`rpc.server <pattern>` or `rpc.event <pattern>`) with `rpc.system`, `rpc.pattern`, `rpc.kind`, and `rpc.message_id` attributes.
3. Because `ctx.Context()` on `MessageContext` carries the linked span context, downstream ORM queries, outbound HTTP calls, and chained RPC calls appear under the same distributed trace waterfall in `/observe` and OTLP exporters.
