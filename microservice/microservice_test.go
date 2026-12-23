package microservice_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
	"github.com/nuulabhq/goforest/microservice"
	"github.com/nuulabhq/goforest/trace"
)

/* ───────────────────────── Shared RPC Types ───────────────────────── */

type SumReq struct {
	Numbers []int `json:"numbers" validate:"required,min=1"`
}

type SumRes struct {
	Total int `json:"total"`
}

type OrderCreatedEvent struct {
	OrderID string `json:"order_id"`
	Amount  int    `json:"amount"`
}

/* ───────────────────────── 1. In-Memory Transport ───────────────────────── */

func TestMemoryTransportRPCValidationErrorsGuardsAndWildcardEvents(t *testing.T) {
	bus := microservice.NewMemoryTransport()
	srv := microservice.NewServer(bus)

	var guardSecret = "svc-secret"
	srv.UseGuards(microservice.GuardFunc(func(ctx *microservice.MessageContext) (bool, error) {
		if ctx.Pattern() == "admin.ping" && ctx.Header("x-service-token") != guardSecret {
			return false, forest.Unauthorized("missing service token")
		}
		return true, nil
	}))

	microservice.Handle(srv, "math.sum", func(_ *microservice.MessageContext, req SumReq) (SumRes, error) {
		total := 0
		for _, n := range req.Numbers {
			total += n
		}
		return SumRes{Total: total}, nil
	})
	microservice.Handle(srv, "admin.ping", func(_ *microservice.MessageContext, _ struct{}) (map[string]string, error) {
		return map[string]string{"pong": "ok"}, nil
	})
	microservice.Handle(srv, "users.get", func(_ *microservice.MessageContext, req struct{ ID string }) (struct{}, error) {
		return struct{}{}, forest.NotFound("user %q not found", req.ID)
	})

	var exactHits, wildcardHits atomic.Int32
	microservice.OnEvent(srv, "order.created", func(_ *microservice.MessageContext, evt OrderCreatedEvent) error {
		if evt.OrderID == "ord_9" {
			exactHits.Add(1)
		}
		return nil
	})
	microservice.OnEvent(srv, "order.*", func(_ *microservice.MessageContext, _ OrderCreatedEvent) error {
		wildcardHits.Add(1)
		return nil
	})

	ctx := context.Background()
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Close(ctx)

	client := microservice.NewClient(bus.Client())
	defer client.Close()

	// 1. Valid Request-Response RPC
	res, err := microservice.Send[SumReq, SumRes](ctx, client, "math.sum", SumReq{Numbers: []int{10, 20, 12}})
	if err != nil || res.Total != 42 {
		t.Fatalf("math.sum: got %+v err=%v", res, err)
	}

	// 2. DTO Validation error round-trips as 422 RPCError
	_, err = microservice.Send[SumReq, SumRes](ctx, client, "math.sum", SumReq{})
	var rpcErr *microservice.RPCError
	if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 RPCError, got %v", err)
	}

	// 3. Guard rejects unauthorized call, allows authorized header
	_, err = microservice.Send[struct{}, map[string]string](ctx, client, "admin.ping", struct{}{})
	if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusUnauthorized {
		t.Fatalf("expected 401 RPCError from guard, got %v", err)
	}
	pong, err := microservice.Send[struct{}, map[string]string](ctx, client, "admin.ping", struct{}{},
		microservice.WithHeader("x-service-token", guardSecret))
	if err != nil || pong["pong"] != "ok" {
		t.Fatalf("expected authorized admin.ping ok, got %v err=%v", pong, err)
	}

	// 4. NotFound HTTPError round-trips cleanly via RPCError.ToHTTPError()
	_, err = microservice.Send[struct{ ID string }, struct{}](ctx, client, "users.get", struct{ ID string }{ID: "u404"})
	if !errors.As(err, &rpcErr) || rpcErr.ToHTTPError().Status != http.StatusNotFound {
		t.Fatalf("expected 404 RPCError, got %v", err)
	}

	// 5. Emit triggers both exact and wildcard subscribers
	if err := client.Emit(ctx, "order.created", OrderCreatedEvent{OrderID: "ord_9", Amount: 500}); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	e2e.Eventually(t, 2*time.Second, 10*time.Millisecond, func() error {
		if exactHits.Load() != 1 || wildcardHits.Load() != 1 {
			return fmt.Errorf("hits exact=%d wildcard=%d", exactHits.Load(), wildcardHits.Load())
		}
		return nil
	})
}

/* ───────────────────────── 2. Live Multiplexed TCP Transport ───────────────────────── */

func TestTCPTransportConcurrentMultiplexingAndEvents(t *testing.T) {
	tcpSrv := microservice.NewTCPServer("127.0.0.1:0")
	srv := microservice.NewServer(tcpSrv)

	microservice.Handle(srv, "echo.num", func(_ *microservice.MessageContext, req struct{ N int }) (struct{ Double int }, error) {
		return struct{ Double int }{Double: req.N * 2}, nil
	})
	var evtCount atomic.Int32
	microservice.OnEvent(srv, "telemetry.ping", func(_ *microservice.MessageContext, _ map[string]any) error {
		evtCount.Add(1)
		return nil
	})

	ctx := context.Background()
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("TCP Start: %v", err)
	}
	defer srv.Close(ctx)

	client := microservice.NewClient(microservice.NewTCPClient(tcpSrv.Addr()))
	defer client.Close()

	// Fire 20 concurrent multiplexed RPC calls over a single persistent TCP connection!
	var wg sync.WaitGroup
	for i := 1; i <= 20; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			res, err := microservice.Send[struct{ N int }, struct{ Double int }](ctx, client, "echo.num", struct{ N int }{N: n})
			if err != nil {
				t.Errorf("TCP Send(%d) failed: %v", n, err)
				return
			}
			if res.Double != n*2 {
				t.Errorf("TCP Send(%d) = %d, want %d", n, res.Double, n*2)
			}
		}(i)
	}
	wg.Wait()

	// Emit async events over TCP
	for range 5 {
		if err := client.Emit(ctx, "telemetry.ping", map[string]any{"ok": true}); err != nil {
			t.Fatalf("TCP Emit: %v", err)
		}
	}
	e2e.Eventually(t, 2*time.Second, 10*time.Millisecond, func() error {
		if evtCount.Load() != 5 {
			return fmt.Errorf("tcp events=%d, want 5", evtCount.Load())
		}
		return nil
	})
}

/* ───────────────────────── 3. Live HTTP/2 gRPC Transport ───────────────────────── */

func TestGRPCTransportRPCAndEvents(t *testing.T) {
	grpcSrv := microservice.NewGRPCServer("127.0.0.1:0")
	srv := microservice.NewServer(grpcSrv)

	microservice.Handle(srv, "math.sum", func(_ *microservice.MessageContext, req SumReq) (SumRes, error) {
		sum := 0
		for _, n := range req.Numbers {
			sum += n
		}
		return SumRes{Total: sum}, nil
	})
	var received atomic.Int32
	microservice.OnEvent(srv, "audit.*", func(_ *microservice.MessageContext, _ map[string]string) error {
		received.Add(1)
		return nil
	})

	ctx := context.Background()
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("gRPC Start: %v", err)
	}
	defer srv.Close(ctx)

	grpcClientTr, err := microservice.NewGRPCClient(grpcSrv.Addr())
	if err != nil {
		t.Fatalf("NewGRPCClient: %v", err)
	}
	client := microservice.NewClient(grpcClientTr)
	defer client.Close()

	res, err := microservice.Send[SumReq, SumRes](ctx, client, "math.sum", SumReq{Numbers: []int{3, 4, 5}})
	if err != nil || res.Total != 12 {
		t.Fatalf("gRPC math.sum: got %+v err=%v", res, err)
	}

	if err := client.Emit(ctx, "audit.login", map[string]string{"user": "timber"}); err != nil {
		t.Fatalf("gRPC Emit: %v", err)
	}
	if received.Load() != 1 {
		t.Fatalf("expected 1 gRPC event received, got %d", received.Load())
	}
}

/* ───────────────────────── 4. Hybrid Forest App + Distributed Trace Propagation ───────────────────────── */

type calcHandler struct{}

func newCalcHandler() *calcHandler { return &calcHandler{} }

func (h *calcHandler) Register(s *microservice.Server) {
	microservice.Handle(s, "billing.total", func(_ *microservice.MessageContext, req SumReq) (SumRes, error) {
		total := 0
		for _, n := range req.Numbers {
			total += n
		}
		return SumRes{Total: total}, nil
	})
}

type gatewayController struct {
	rpc *microservice.Client
}

func newGatewayController(rpc *microservice.Client) *gatewayController {
	return &gatewayController{rpc: rpc}
}

func (c *gatewayController) Routes(r *forest.Router) {
	r.POST("/checkout/total", forest.Handle(func(ctx *forest.Ctx, req SumReq) (SumRes, error) {
		res, err := microservice.Send[SumReq, SumRes](ctx.Context(), c.rpc, "billing.total", req)
		if err != nil {
			var rpcErr *microservice.RPCError
			if errors.As(err, &rpcErr) {
				return SumRes{}, rpcErr.ToHTTPError()
			}
			return SumRes{}, err
		}
		return res, nil
	}))
}

func TestHybridForestAppHTTPToTCPMicroserviceWithDistributedTracing(t *testing.T) {
	traceStore := trace.NewMemoryStore(100)

	// Start backend TCP Microservice (can live in another binary or right inside a Hybrid App!)
	tcpSrv := microservice.NewTCPServer("127.0.0.1:0")
	backendApp := forest.New([]*forest.Module{
		trace.Module(trace.ModuleOptions{Store: traceStore, SetGlobal: true}),
		microservice.Module(microservice.ModuleOptions{
			Transport: tcpSrv,
			Handlers:  []any{newCalcHandler},
		}),
	}, forest.WithHealthCheck(false))

	if err := backendApp.Bootstrap(context.Background()); err != nil {
		t.Fatalf("backendApp.Bootstrap: %v", err)
	}
	defer backendApp.Close(context.Background())

	// Start HTTP API Gateway connected to the TCP Microservice via ClientModule
	rpcClient := microservice.NewClient(microservice.NewTCPClient(tcpSrv.Addr()))
	gatewayApp := forest.New([]*forest.Module{
		trace.Module(trace.ModuleOptions{Store: traceStore, SetGlobal: true}),
		microservice.ClientModule(rpcClient),
		forest.NewModule("gateway").Controllers(newGatewayController),
	})
	gatewayApp.UseInterceptors(trace.Interceptor())

	suite := e2e.Start(t, gatewayApp)

	// Single HTTP call flows: HTTP Gateway -> TCP Client -> TCP Server -> CalcHandler!
	resp := suite.Post("/checkout/total").JSON(SumReq{Numbers: []int{15, 25, 10}}).Do().
		ExpectCreated().
		ExpectJSONPath("$.total", 50)

	// Verify ONE unified trace tree contains HTTP + rpc.client + rpc.server spans!
	traceID := resp.Headers.Get("X-Trace-ID")
	spans, ok := traceStore.Trace(traceID)
	if !ok {
		t.Fatalf("expected trace %q in store", traceID)
	}
	var sawHTTP, sawClient, sawServer bool
	for _, sp := range spans {
		switch {
		case sp.Kind == trace.KindHTTP:
			sawHTTP = true
		case sp.Name == "rpc.client billing.total":
			sawClient = true
		case sp.Name == "rpc.server billing.total":
			sawServer = true
		}
	}
	if !sawHTTP || !sawClient || !sawServer {
		t.Fatalf("expected unified cross-service trace (http=%v client=%v server=%v); spans=%+v", sawHTTP, sawClient, sawServer, spans)
	}
}
