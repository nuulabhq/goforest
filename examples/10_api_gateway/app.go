package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/httpclient"
	"github.com/nuulabhq/goforest/metrics"
	"github.com/nuulabhq/goforest/microservice"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/trace"
)

/* ───────────────────────── Microservice & Pricing Contracts ───────────────────────── */

type UserGetReq struct {
	UserID string `json:"user_id" validate:"required"`
}

type UserDTO struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Tier  string `json:"tier"`
}

type UserViewedEvent struct {
	UserID    string `json:"user_id"`
	Source    string `json:"source"`
	Timestamp string `json:"timestamp"`
}

type OrdersListReq struct {
	UserID string `json:"user_id" validate:"required"`
}

type OrderDTO struct {
	ID          string `json:"id"`
	Item        string `json:"item"`
	AmountCents int64  `json:"amount_cents"`
	Status      string `json:"status"`
}

type OrdersListRes struct {
	UserID string     `json:"user_id"`
	Orders []OrderDTO `json:"orders"`
}

type PricingQuote struct {
	UserID      string  `json:"user_id"`
	Currency    string  `json:"currency"`
	DiscountPct float64 `json:"discount_pct"`
	CreditCents int64   `json:"credit_cents"`
	PlanSummary string  `json:"plan_summary"`
}

/* ───────────────────────── Backend 1: Users Microservice (Live TCP) ───────────────────────── */

type UsersMicroservice struct {
	Server    *microservice.Server
	Transport *microservice.TCPServerTransport

	mu          sync.Mutex
	users       map[string]UserDTO
	viewedLog   []UserViewedEvent
	viewedCount atomic.Int64
}

func StartUsersTCPService(ctx context.Context, addr string) (*UsersMicroservice, error) {
	tr := microservice.NewTCPServer(addr)
	srv := microservice.NewServer(tr)
	svc := &UsersMicroservice{
		Server:    srv,
		Transport: tr,
		users: map[string]UserDTO{
			"usr_1": {ID: "usr_1", Name: "Ada Lovelace", Email: "ada@forestedge.dev", Tier: "enterprise"},
			"usr_2": {ID: "usr_2", Name: "Grace Hopper", Email: "grace@forestedge.dev", Tier: "pro"},
		},
	}

	microservice.Handle(srv, "users.get", func(_ *microservice.MessageContext, req UserGetReq) (UserDTO, error) {
		svc.mu.Lock()
		u, ok := svc.users[req.UserID]
		svc.mu.Unlock()
		if !ok {
			return UserDTO{}, forest.NotFound("user %q not found", req.UserID)
		}
		return u, nil
	})

	microservice.OnEvent(srv, "users.viewed", func(_ *microservice.MessageContext, evt UserViewedEvent) error {
		svc.mu.Lock()
		svc.viewedLog = append(svc.viewedLog, evt)
		svc.mu.Unlock()
		svc.viewedCount.Add(1)
		return nil
	})

	if err := srv.Start(ctx); err != nil {
		return nil, err
	}
	return svc, nil
}

func (s *UsersMicroservice) ViewedCount() int64 {
	return s.viewedCount.Load()
}

func (s *UsersMicroservice) LastViewed() (UserViewedEvent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.viewedLog) == 0 {
		return UserViewedEvent{}, false
	}
	return s.viewedLog[len(s.viewedLog)-1], true
}

func (s *UsersMicroservice) Close(ctx context.Context) error {
	return s.Server.Close(ctx)
}

/* ───────────────────────── Backend 2: Orders Microservice (Live HTTP/2 gRPC) ───────────────────────── */

type OrdersMicroservice struct {
	Server    *microservice.Server
	Transport *microservice.GRPCServerTransport
	orders    map[string][]OrderDTO
}

func StartOrdersGRPCService(ctx context.Context, addr string) (*OrdersMicroservice, error) {
	tr := microservice.NewGRPCServer(addr)
	srv := microservice.NewServer(tr)
	svc := &OrdersMicroservice{
		Server:    srv,
		Transport: tr,
		orders: map[string][]OrderDTO{
			"usr_1": {
				{ID: "ord_101", Item: "Forest Cloud Dedicated Cluster", AmountCents: 24900, Status: "paid"},
				{ID: "ord_102", Item: "Multi-Region Edge Package", AmountCents: 9900, Status: "paid"},
			},
			"usr_2": {
				{ID: "ord_201", Item: "Forest Pro Workspace", AmountCents: 4900, Status: "paid"},
			},
		},
	}

	microservice.Handle(srv, "orders.list", func(_ *microservice.MessageContext, req OrdersListReq) (OrdersListRes, error) {
		list := svc.orders[req.UserID]
		if list == nil {
			list = []OrderDTO{}
		}
		return OrdersListRes{UserID: req.UserID, Orders: list}, nil
	})

	if err := srv.Start(ctx); err != nil {
		return nil, err
	}
	return svc, nil
}

func (s *OrdersMicroservice) Close(ctx context.Context) error {
	return s.Server.Close(ctx)
}

/* ───────────────────────── Main ForestEdge API Gateway ───────────────────────── */

type AppConfig struct {
	PricingBaseURL string
	PricingRetries int
	RetryWait      time.Duration
}

type ForestEdgeApp struct {
	App          *forest.App
	UsersSvc     *UsersMicroservice
	OrdersSvc    *OrdersMicroservice
	UsersClient  *microservice.Client
	OrdersClient *microservice.Client
	PricingHTTP  *httpclient.Client
}

// NewForestEdgeApp boots live TCP Users + live HTTP/2 gRPC Orders microservices and wires the Forest HTTP Gateway.
func NewForestEdgeApp(ctx context.Context, cfg AppConfig) (*ForestEdgeApp, error) {
	if cfg.PricingRetries <= 0 {
		cfg.PricingRetries = 2
	}
	if cfg.RetryWait <= 0 {
		cfg.RetryWait = 10 * time.Millisecond
	}

	usersSvc, err := StartUsersTCPService(ctx, "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("start users tcp service: %w", err)
	}

	ordersSvc, err := StartOrdersGRPCService(ctx, "127.0.0.1:0")
	if err != nil {
		_ = usersSvc.Close(ctx)
		return nil, fmt.Errorf("start orders grpc service: %w", err)
	}

	usersClient := microservice.NewClient(microservice.NewTCPClient(usersSvc.Transport.Addr()))
	grpcTr, err := microservice.NewGRPCClient(ordersSvc.Transport.Addr())
	if err != nil {
		_ = usersClient.Close()
		_ = ordersSvc.Close(ctx)
		_ = usersSvc.Close(ctx)
		return nil, fmt.Errorf("dial orders grpc service: %w", err)
	}
	ordersClient := microservice.NewClient(grpcTr)

	pricingClient := httpclient.New(httpclient.Config{
		BaseURL:   cfg.PricingBaseURL,
		Timeout:   5 * time.Second,
		Retries:   cfg.PricingRetries,
		RetryWait: cfg.RetryWait,
		DefaultHeaders: map[string]string{
			"X-Gateway": "ForestEdge",
		},
	})

	gwCtrl := forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/dashboard/:user_id", func(c *forest.Ctx) error {
			userID := c.Param("user_id")

			// 1. Fetch user profile over multiplexed TCP RPC (translating RPCError cleanly to HTTP)
			user, err := microservice.Send[UserGetReq, UserDTO](c.Context(), usersClient, "users.get", UserGetReq{UserID: userID})
			if err != nil {
				var rpcErr *microservice.RPCError
				if errors.As(err, &rpcErr) {
					return rpcErr.ToHTTPError()
				}
				return forest.NewHTTPError(http.StatusBadGateway, "USERS_UPSTREAM_ERROR", err.Error())
			}

			// 2. Fetch orders over HTTP/2 gRPC RPC
			ordersRes, err := microservice.Send[OrdersListReq, OrdersListRes](c.Context(), ordersClient, "orders.list", OrdersListReq{UserID: userID})
			if err != nil {
				var rpcErr *microservice.RPCError
				if errors.As(err, &rpcErr) {
					return rpcErr.ToHTTPError()
				}
				return forest.NewHTTPError(http.StatusBadGateway, "ORDERS_UPSTREAM_ERROR", err.Error())
			}

			// 3. Fetch pricing info via httpclient.Client (with retries on transient 5xx)
			var pricing PricingQuote
			if cfg.PricingBaseURL != "" {
				pResp, pErr := httpclient.Get[PricingQuote](c.Context(), pricingClient, "/pricing/"+userID)
				if pErr != nil {
					return forest.NewHTTPError(http.StatusBadGateway, "PRICING_UPSTREAM_ERROR", pErr.Error())
				}
				pricing = pResp.Data
			} else {
				pricing = PricingQuote{
					UserID:      userID,
					Currency:    "USD",
					DiscountPct: 10.0,
					CreditCents: 5000,
					PlanSummary: "Default enterprise gateway pricing quote",
				}
			}

			// 4. Emit async users.viewed event over TCP
			_ = usersClient.Emit(c.Context(), "users.viewed", UserViewedEvent{
				UserID:    userID,
				Source:    "gateway.dashboard",
				Timestamp: time.Now().UTC().Format(time.RFC3339),
			})

			var totalSpent int64
			for _, o := range ordersRes.Orders {
				totalSpent += o.AmountCents
			}

			return c.OK(map[string]any{
				"gateway":           "ForestEdge",
				"protocols":         []string{"tcp", "grpc", "http"},
				"user":              user,
				"orders":            ordersRes.Orders,
				"order_count":       len(ordersRes.Orders),
				"total_spent_cents": totalSpent,
				"pricing":           pricing,
			})
		}).Summary("Aggregated multi-protocol user dashboard (TCP + gRPC + HTTP)").Tags("Gateway")
	})

	reg := metrics.NewMetrics()
	traceStore := trace.NewMemoryStore(500)
	obs := observe.NewCollector(traceStore)
	trace.SetRecorder(obs)
	setGlobalFalse := false

	app := forest.New([]*forest.Module{
		trace.Module(trace.ModuleOptions{Store: traceStore, MountAPI: true, SetGlobal: false}),
		metrics.Module(reg),
		observe.Module(observe.ModuleOptions{Collector: obs, SetGlobal: &setGlobalFalse}),
		forest.NewModule("gateway").Controllers(gwCtrl),
	},
		forest.WithName("ForestEdge"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "ForestEdge Multi-Protocol API Gateway",
			Version:     "1.0.0",
			Description: "Aggregates live TCP Users microservice, live HTTP/2 gRPC Orders microservice, and HTTP Pricing service",
		}),
		forest.WithHealthChecks(forest.MemoryHealthCheck(512<<20)),
	)

	// Compress (gzip & deflate), Helmet security headers, and dynamic CORS
	app.Use(
		forest.Recover(app.Logger()),
		forest.RequestID(),
		forest.Helmet(),
		forest.CORS(forest.CORSConfig{
			AllowOriginFunc: func(origin string) bool {
				return strings.HasSuffix(origin, ".forestedge.dev") || origin == "https://forestedge.dev"
			},
			AllowCredentials: true,
			AllowMethods:     []string{"GET", "POST", "OPTIONS"},
			AllowHeaders:     []string{"Origin", "Content-Type", "Accept", "Authorization"},
			ExposeHeaders:    []string{"X-Request-ID"},
		}),
		forest.Compress(forest.CompressConfig{MinSize: 64}),
	)
	app.UseInterceptors(trace.Interceptor(), metrics.Interceptor(reg))

	if err := app.Init(ctx); err != nil {
		_ = ordersClient.Close()
		_ = usersClient.Close()
		_ = ordersSvc.Close(ctx)
		_ = usersSvc.Close(ctx)
		return nil, err
	}

	return &ForestEdgeApp{
		App:          app,
		UsersSvc:     usersSvc,
		OrdersSvc:    ordersSvc,
		UsersClient:  usersClient,
		OrdersClient: ordersClient,
		PricingHTTP:  pricingClient,
	}, nil
}

// Close gracefully shuts down the HTTP gateway, microservice clients, and TCP/gRPC servers.
func (f *ForestEdgeApp) Close(ctx context.Context) error {
	_ = f.App.Close(ctx)
	_ = f.OrdersClient.Close()
	_ = f.UsersClient.Close()
	_ = f.OrdersSvc.Close(ctx)
	return f.UsersSvc.Close(ctx)
}
