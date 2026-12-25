# Connect HTTP to a service

Expose a delivery service through an HTTP endpoint, pass request metadata to the service and translate its business errors back into HTTP responses.

## Decide which layer owns each check

An HTTP endpoint quotes delivery for a depot. A service owns the price and the list of supported regions. The controller accepts a depot identifier and calls `delivery.quote`. The service checks whether it can quote for the calling region before it parses the payload. An interceptor measures the handler result, including any validation error.

Use [Module](/reference/microservice#Module) to run the service with the application. Register handler instances or constructor functions in `ModuleOptions.Handlers`. Forest resolves constructor dependencies and invokes each handler's `Register` method during module initialization. Bootstrap starts the transport and module destruction closes it. [ClientModule](/reference/microservice#ClientModule) exposes one client through dependency injection and closes it during shutdown.

## Serve a quote through an HTTP gateway

Put transport ownership in the application, keep validation on the message contract and translate a downstream business error at the HTTP boundary. The region in this example comes from deployment configuration. A real multi-region application can derive it from a verified account.

```go
package example

import (
	"errors"
	"time"

	"github.com/nuulabhq/goforest"
	ms "github.com/nuulabhq/goforest/microservice"
)

type Depot struct {
	ID string `json:"depot" validate:"required"`
}
type Quote struct {
	Cents int `json:"cents"`
}

func Checkout(transport ms.ClientTransport, region string) *forest.App {
	client := ms.NewClient(transport, ms.WithDefaultTimeout(time.Second))
	controller := func(rpc *ms.Client) forest.ControllerFunc {
		return func(r *forest.Router) {
			r.GET("/quote", func(c *forest.Ctx) error {
				q := Depot{ID: c.Query("depot")}
				result, err := ms.Send[Depot, Quote](c.Context(), rpc,
					"delivery.quote", q, ms.WithHeader("X-Region", region))
				var remote *ms.RPCError
				if errors.As(err, &remote) {
					return remote.ToHTTPError()
				}
				if err != nil {
					return forest.ServiceUnavailable("delivery unavailable")
				}
				return c.OK(result)
			})
		}
	}
	return forest.New([]*forest.Module{
		ms.ClientModule(client),
		forest.NewModule("checkout").Controllers(controller),
	})
}
```

Create the application with `Checkout(ms.NewTCPClient("127.0.0.1:9000"), "north")`. On the service side, register the operation on your `*ms.Server`. Here `lookup` supplies the quote for a region and depot.

```go
allowed := ms.GuardFunc(func(c *ms.MessageContext) (bool, error) {
	return supportedRegion(c.Header("X-Region")), nil
})
ms.Handle(server, "delivery.quote", func(c *ms.MessageContext, q Depot) (Quote, error) {
	return lookup(c.Context(), c.Header("X-Region"), q.ID)
}, ms.WithGuards(allowed))
```

The region check verifies where the service operates. Authenticate the calling service separately. Request `GET /quote?depot=ridge`. A successful lookup returns the amount in cents. A missing depot parameter produces `422` at the downstream validator, which the gateway preserves. A connection failure becomes `503`.

## Trace the order of execution

1. Dispatch selects the operation and creates a [MessageContext](/reference/microservice#MessageContext). The context exposes the pattern, message ID, kind and headers. With a configured Forest container, each dispatch gets a child container.
2. Server-wide guards run first, then route guards. Returning false with no error gives 403. Return a specific Forest error when another outcome is appropriate.
3. Global interceptors wrap route interceptors. Each receives the raw JSON and decides whether to call `next`. Calling it twice would execute the operation twice.
4. The typed handler decodes and validates its request, invokes the domain code, then returns through the interceptors. Convert [RPCError](/reference/microservice#RPCError) to an HTTP error at the gateway.

Use a server-wide interceptor for metrics on admitted calls. Count denied messages inside the guard if those are important to your dashboard. Event dispatch repeats this sequence for every matching subscriber.

## Diagnose startup and tracing issues

If a memory client reports that its server has not started, confirm that the module and client share the same bus instance. Omitting `Transport` constructs a private memory transport. Use `Bootstrap` or the test helper's `Start` so the server lifecycle hook runs before a direct client call.

For several downstream services, register [ClientsModule](/reference/microservice#ClientsModule) and resolve the named clients through `ClientRegistry.Get`. Use the request context on outbound calls to carry the active trace. The following integration test uses the HTTP tracing interceptor and a TCP server, then checks that both RPC spans appear under the original HTTP trace.

```bash
go test ./microservice -run TestHybridForestAppHTTPToTCPMicroserviceWithDistributedTracing -v
```

Review [request timeouts](/docs/microservices/request-reply), [event subscribers](/docs/microservices/events), and the [API gateway example](/examples/10_api_gateway) when separating the two processes.

## Test the whole path without a port

Save `quote_test.go` and run `go test -v /path/to/quote_test.go` from the Forest checkout. This example uses a fixed region to exercise header propagation. In a deployed service, derive the region from trusted application state and authenticate callers independently. A header alone is just metadata.

```go
package example_test

import (
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	forest "github.com/nuulabhq/goforest"
	ms "github.com/nuulabhq/goforest/microservice"
	foresttest "github.com/nuulabhq/goforest/testing"
)

type depotQuery struct {
	Depot string `json:"depot" validate:"required"`
}
type depotQuote struct {
	Cents int `json:"cents"`
}
type quoteService struct{}

func (quoteService) Register(server *ms.Server) {
	allowed := ms.GuardFunc(func(c *ms.MessageContext) (bool, error) {
		return c.Header("X-Region") == "north", nil
	})
	ms.Handle(server, "delivery.quote", func(_ *ms.MessageContext, q depotQuery) (depotQuote, error) {
		if q.Depot != "ridge" {
			return depotQuote{}, forest.NotFound("depot unavailable")
		}
		return depotQuote{Cents: 550}, nil
	}, ms.WithGuards(allowed))
}

func TestDeliveryPipeline(t *testing.T) {
	bus := ms.NewMemoryTransport()
	client := ms.NewClient(bus.Client())
	var calls, failures atomic.Int32
	observe := ms.InterceptorFunc(func(c *ms.MessageContext, raw json.RawMessage,
		next ms.HandlerFunc) (any, error) {
		calls.Add(1)
		out, err := next(c, raw)
		if err != nil {
			failures.Add(1)
		}
		return out, err
	})
	controller := func(rpc *ms.Client) forest.ControllerFunc {
		return func(r *forest.Router) {
			r.GET("/quote", func(c *forest.Ctx) error {
				q := depotQuery{Depot: c.Query("depot")}
				result, err := ms.Send[depotQuery, depotQuote](c.Context(), rpc,
					"delivery.quote", q, ms.WithHeader("x-region", "north"))
				if err != nil {
					var remote *ms.RPCError
					if errors.As(err, &remote) {
						return remote.ToHTTPError()
					}
					return err
				}
				return c.OK(result)
			})
		}
	}
	app := foresttest.New(t, []*forest.Module{
		ms.Module(ms.ModuleOptions{
			Transport: bus, Handlers: []any{quoteService{}},
			Interceptors: []ms.Interceptor{observe},
		}),
		ms.ClientModule(client),
		forest.NewModule("checkout").Controllers(controller),
	}).Start()

	app.Get("/quote").Query("depot", "ridge").Do().ExpectStatus(200).ExpectBodyContains("550")
	app.Get("/quote").Query("depot", "missing").Do().ExpectStatus(404)
	app.Get("/quote").Do().ExpectStatus(422)

	_, err := ms.Send[depotQuery, depotQuote](t.Context(), client, "delivery.quote", depotQuery{})
	var remote *ms.RPCError
	if !errors.As(err, &remote) || remote.Status != 403 {
		t.Fatalf("expected missing-region denial, got %v", err)
	}
	if calls.Load() != 3 || failures.Load() != 2 {
		t.Fatalf("observed %d calls and %d errors", calls.Load(), failures.Load())
	}
}
```

Three requests reach the interceptor. The unknown depot produces a domain error. The missing depot produces a validation error. The direct call bypasses HTTP and omits the region header. Its empty payload would fail validation, but the guard rejects it first. No additional interceptor invocation occurs.
