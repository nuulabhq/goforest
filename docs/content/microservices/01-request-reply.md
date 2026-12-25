# Call a service with typed requests

Send a stock query to an inventory service, distinguish an unknown item from zero inventory and keep retries within the caller’s deadline.

## Write down the contract

A checkout page needs to know how many packs are available before it can offer delivery. Use a request and reply for that lookup. The caller needs the answer immediately. A low-stock notification can travel separately as an [event](/docs/microservices/events).

Choose a stable operation name such as `inventory.lookup`. Register an exact match with [Handle](/reference/microservice#Handle). Each request name selects one handler. Registering another handler for the same name replaces the earlier one. The service and caller can share Go types or maintain separate types with matching JSON fields. Give each exported wire field an explicit JSON name and test a sample message when changing those fields.

## Implement the operation and its caller

A server handler gets a `MessageContext`. Pass its Go context to the inventory repository. Keep the operation name and both message structs in a small contract package if the server and checkout live in separate binaries.

```go
package example

import (
	"context"
	"time"

	"github.com/nuulabhq/goforest"
	ms "github.com/nuulabhq/goforest/microservice"
)

const StockLookup = "inventory.lookup"

type Lookup struct {
	SKU string `json:"sku" validate:"required"`
}
type Stock struct {
	Available int `json:"available"`
}
type Inventory struct {
	Find func(context.Context, string) (int, bool, error)
}

func (svc Inventory) Register(server *ms.Server) {
	ms.Handle(server, StockLookup, func(c *ms.MessageContext, req Lookup) (Stock, error) {
		count, found, err := svc.Find(c.Context(), req.SKU)
		if err != nil {
			return Stock{}, err
		}
		if !found {
			return Stock{}, forest.NotFound("unknown SKU")
		}
		return Stock{Available: count}, nil
	})
}

func Available(ctx context.Context, client *ms.Client, sku string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
	defer cancel()
	reply, err := ms.Send[Lookup, Stock](ctx, client, StockLookup, Lookup{sku},
		ms.WithTimeout(300*time.Millisecond), ms.WithRetries(1))
	return reply.Available, err
}
```

Register `Inventory{Find: repo.FindStock}` with the service. To run it beside an existing HTTP application, mount the service module with its own transport. This example accepts connections only from the same machine.

```go
inventory := ms.Module(ms.ModuleOptions{
	Transport: ms.NewTCPServer("127.0.0.1:9000"),
	Handlers: []any{Inventory{Find: repo.FindStock}},
})
app := forest.New([]*forest.Module{inventory})
return app.ListenContext(ctx, "127.0.0.1:8080")
```

In checkout, create one shared `ms.NewClient(ms.NewTCPClient("127.0.0.1:9000"))` and close it during shutdown. Pass the current request context into `Available`. A reply of `{"available":0}` means a known item has no stock. Treat the result as unavailable information if the call returns an error. Confusing those states can hide a service outage from customers.

## Interpret errors at the caller

[Send](/reference/microservice#Send) returns the response type's zero value on error. Check the error before using `Available` or an unavailable service could appear to have sold its last pack.

| Failure | Observable result | Next check |
| --- | --- | --- |
| Request cannot be encoded | Local marshal error | Remove unsupported JSON values from the request. |
| Payload has an incompatible type | 400 RPC error | Compare the sender's wire fields with the service's DTO. |
| Validation fails | 422 RPC error | Inspect required fields and validation details. |
| Handler returns a Forest error | RPC status, code, message and details | Translate with [ToHTTPError](/reference/microservice#RPCError.ToHTTPError) at the HTTP boundary. |
| Transport fails | Transport or context error | Check startup, address, cancellation and deadline. |

An empty or JSON `null` reply can decode to the zero value without an error. Make absence explicit in the contract when zero is a meaningful result.

## Budget retries before splitting processes

The default client timeout is ten seconds per attempt. `WithDefaultTimeout` changes it for the client. `WithTimeout` overrides that value for a single call. The example allows up to two attempts of 500 ms each. Bound the full operation with the parent context, leaving time for the HTTP caller to serialize a response.

`WithRetries(1)` retries a transport error once without a delay if the parent context still allows it. An RPC error carried by a successful transport reply exits the retry loop. That explains why the unknown SKU reached the handler once. A caller timeout can happen after the server performed work. Give write operations an application-level idempotency key before enabling retries.

Keep the same handlers when moving to `NewTCPServer` and `NewTCPClient` or Forest's gRPC bus. The latter carries Forest JSON envelopes through its registered codec. Verify the chosen transport against the checkout's loopback tests.

```bash
go test ./microservice -run 'Test(MemoryTransportRPCValidationErrorsGuardsAndWildcardEvents|TCPTransportConcurrentMultiplexingAndEvents|GRPCTransportRPCAndEvents)$' -v
```

Continue with [the service pipeline](/docs/microservices/service-pipeline) to connect a Forest controller to a service.

## Run a complete lookup in one process

Save `inventory_test.go` and run `go test -v /path/to/inventory_test.go` from the Forest checkout. [MemoryTransport](/reference/microservice#MemoryTransport) uses no listening port. Requests and responses still go through JSON serialization, so this exercises the same typed handler and validation as a remote call.

```go
package example_test

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	forest "github.com/nuulabhq/goforest"
	ms "github.com/nuulabhq/goforest/microservice"
)

func TestStockLookup(t *testing.T) {
	type lookup struct {
		SKU string `json:"sku" validate:"required"`
	}
	type stock struct {
		Available int `json:"available"`
	}
	bus := ms.NewMemoryTransport()
	server := ms.NewServer(bus)
	var calls atomic.Int32
	ms.Handle(server, "inventory.lookup", func(_ *ms.MessageContext, q lookup) (stock, error) {
		calls.Add(1)
		if q.SKU != "pack" {
			return stock{}, forest.NotFound("unknown SKU")
		}
		return stock{Available: 7}, nil
	})
	if err := server.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer server.Close(t.Context())
	client := ms.NewClient(bus.Client(), ms.WithDefaultTimeout(time.Second))
	defer client.Close()

	fetch := func(pattern, sku string) (stock, error) {
		return ms.Send[lookup, stock](t.Context(), client, pattern, lookup{SKU: sku},
			ms.WithTimeout(500*time.Millisecond), ms.WithRetries(1))
	}
	result, err := fetch("inventory.lookup", "pack")
	if err != nil || result.Available != 7 {
		t.Fatalf("stock=%+v err=%v", result, err)
	}
	for _, tc := range []struct {
		pattern string
		sku     string
		status  int
	}{
		{"inventory.lookup", "", 422},
		{"inventory.lookup", "unknown", 404},
		{"inventory.missing", "pack", 404},
	} {
		_, err := fetch(tc.pattern, tc.sku)
		var rpc *ms.RPCError
		if !errors.As(err, &rpc) || rpc.ToHTTPError().Status != tc.status {
			t.Fatalf("pattern=%s sku=%q got %v", tc.pattern, tc.sku, err)
		}
	}
	if calls.Load() != 2 {
		t.Fatalf("expected two domain lookups, got %d", calls.Load())
	}
}
```

Four client calls invoke the business function twice. The request for `pack` succeeds. A missing SKU fails validation before entering the function. An unknown SKU reaches the function and produces a domain error. The final request has no handler. Both 404 cases have the same status, but different messages and causes.
