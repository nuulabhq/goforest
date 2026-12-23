package main

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/metrics"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/orm"
	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/webhook"
)

/* ───────────────────────── Entities & DTOs ───────────────────────── */

// WebhookEndpoint represents a registered downstream webhook subscriber stored in SQLite.
type WebhookEndpoint struct {
	orm.Model
	URL    string `orm:"notNull" json:"url"`
	Secret string `orm:"notNull" json:"secret"`
	Active bool   `orm:"notNull" json:"active"`
}

func (WebhookEndpoint) TableName() string { return "webhook_endpoints" }

// DeliveryLog records the result of every outbound webhook delivery attempt in SQLite.
type DeliveryLog struct {
	orm.Model
	EndpointID int64  `orm:"notNull,index" json:"endpoint_id"`
	MsgID      string `orm:"notNull,index" json:"msg_id"`
	Event      string `orm:"notNull" json:"event"`
	StatusCode int    `orm:"notNull" json:"status_code"`
	Delivered  bool   `orm:"notNull" json:"delivered"`
	Attempts   int    `orm:"notNull" json:"attempts"`
	Error      string `json:"error,omitempty"`
}

func (DeliveryLog) TableName() string { return "delivery_logs" }

// RegisterEndpointReq creates a downstream webhook delivery target.
type RegisterEndpointReq struct {
	URL    string `json:"url" validate:"required"`
	Secret string `json:"secret" validate:"required,min=6"`
	Active *bool  `json:"active,omitempty"`
}

/* ───────────────────────── App Configuration & Wiring ───────────────────────── */

// AppConfig configures a BarkHook Webhook Relay instance.
type AppConfig struct {
	SQLiteDSN      string
	InboundSecrets []string
	MaxRetries     int
	InitialDelay   time.Duration
}

// BarkHookApp bundles the Forest app, repositories, and webhook components.
type BarkHookApp struct {
	App        *forest.App
	Engine     *orm.Engine
	SQLDB      *sql.DB
	Endpoints  *orm.Repository[WebhookEndpoint]
	Deliveries *orm.Repository[DeliveryLog]
	Dispatcher *webhook.Dispatcher
	Dedupe     *webhook.MemoryDedupeStore
}

// NewBarkHookApp wires the Svix-style BarkHook Webhook Ingestion & Outbound Delivery Relay.
func NewBarkHookApp(ctx context.Context, cfg AppConfig) (*BarkHookApp, error) {
	if cfg.SQLiteDSN == "" {
		cfg.SQLiteDSN = fmt.Sprintf("file:barkhook_%d?mode=memory&cache=shared", time.Now().UnixNano())
	}
	if len(cfg.InboundSecrets) == 0 {
		cfg.InboundSecrets = []string{
			"whsec_YmFya2hvb2stc3RhbmRhcmQtc2VjcmV0",
			"github-webhook-shared-secret",
		}
	}
	if cfg.MaxRetries <= 0 {
		cfg.MaxRetries = 3
	}
	if cfg.InitialDelay <= 0 {
		cfg.InitialDelay = 15 * time.Millisecond
	}

	sqlDB, err := sql.Open("sqlite", cfg.SQLiteDSN)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if _, err := sqlDB.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("enable foreign_keys: %w", err)
	}

	engine := orm.NewSQL(sqlDB, orm.SQLiteDialect{})
	models := []any{WebhookEndpoint{}, DeliveryLog{}}
	if err := engine.AutoMigrate(ctx, models...); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("auto-migrate: %w", err)
	}
	if rep, err := engine.VerifyModels(ctx, models...); err != nil || rep.Err() != nil {
		_ = sqlDB.Close()
		if err != nil {
			return nil, fmt.Errorf("verify models: %w", err)
		}
		return nil, rep.Err()
	}

	epRepo := orm.NewRepository[WebhookEndpoint](engine)
	delivRepo := orm.NewRepository[DeliveryLog](engine)
	dedupeStore := webhook.NewMemoryDedupeStore()
	dispatcher := webhook.NewDispatcher(webhook.DispatcherConfig{
		MaxRetries:   cfg.MaxRetries,
		InitialDelay: cfg.InitialDelay,
		Timeout:      5 * time.Second,
	})

	// Management API under /api
	mgmtCtrl := forest.ControllerFunc(func(r *forest.Router) {
		r.POST("/endpoints", func(c *forest.Ctx) error {
			var req RegisterEndpointReq
			if err := c.BindJSON(&req); err != nil {
				return err
			}
			active := true
			if req.Active != nil {
				active = *req.Active
			}
			ep := WebhookEndpoint{
				URL:    strings.TrimSpace(req.URL),
				Secret: req.Secret,
				Active: active,
			}
			if err := epRepo.Create(c.Context(), &ep); err != nil {
				return err
			}
			return c.Created(ep)
		}).Summary("Register downstream webhook endpoint").Tags("Endpoints")

		r.GET("/endpoints", func(c *forest.Ctx) error {
			eps, err := epRepo.Query().OrderBy("id", orm.Asc).Limit(100).All(c.Context())
			if err != nil {
				return err
			}
			return c.OK(map[string]any{"items": eps, "count": len(eps)})
		}).Summary("List registered webhook endpoints").Tags("Endpoints")

		r.GET("/deliveries", func(c *forest.Ctx) error {
			q := delivRepo.Query().OrderBy("id", orm.Asc)
			if mid := c.Query("msg_id"); mid != "" {
				q = q.WhereEq("msg_id", mid)
			}
			logs, err := q.Limit(200).All(c.Context())
			if err != nil {
				return err
			}
			return c.OK(map[string]any{
				"items": logs,
				"count": len(logs),
			})
		}).Summary("List outbound webhook delivery logs").Tags("Deliveries")
	})

	// Inbound ingestion endpoint POST /ingest protected by forest.RawBody + webhook.VerifyInterceptor
	// Supports BOTH Standard Webhooks (webhook-id/timestamp/signature) AND GitHub (X-Hub-Signature-256 + X-GitHub-Delivery)
	ingestCtrl := forest.ControllerFunc(func(r *forest.Router) {
		r.POST("/ingest", func(c *forest.Ctx) error {
			raw := c.RawBody()
			parsed := webhook.ParsePayload(raw, c.Request().Header)
			eventName := parsed.Event
			if eventName == "" {
				eventName = "webhook.ingested"
			}
			msgID, _ := forest.GetAs[string](c, "webhook_id")
			if msgID == "" {
				msgID = fmt.Sprintf("msg_%d", time.Now().UnixNano())
			}

			endpoints, err := epRepo.Query().WhereEq("active", true).OrderBy("id", orm.Asc).Limit(100).All(c.Context())
			if err != nil {
				return err
			}

			results := make([]DeliveryLog, 0, len(endpoints))
			deliveredCount := 0
			for _, ep := range endpoints {
				rec, dErr := dispatcher.Dispatch(c.Context(), webhook.OutgoingWebhook{
					ID:      msgID,
					URL:     ep.URL,
					Event:   eventName,
					Secret:  ep.Secret,
					Payload: raw,
				})
				logEntry := DeliveryLog{
					EndpointID: ep.ID,
					MsgID:      msgID,
					Event:      eventName,
				}
				if rec != nil {
					logEntry.StatusCode = rec.StatusCode
					logEntry.Delivered = rec.Delivered
					logEntry.Attempts = rec.Attempts
					logEntry.Error = rec.Error
				} else if dErr != nil {
					logEntry.Error = dErr.Error()
				}
				if logEntry.Delivered {
					deliveredCount++
				}
				if err := delivRepo.Create(c.Context(), &logEntry); err != nil {
					return err
				}
				results = append(results, logEntry)
			}

			return c.OK(map[string]any{
				"msg_id":          msgID,
				"event":           eventName,
				"targets":         len(endpoints),
				"delivered_count": deliveredCount,
				"deliveries":      results,
			})
		}).
			Use(forest.RawBody()).
			Interceptors(webhook.VerifyInterceptor(webhook.VerifyConfig{
				Secrets:   cfg.InboundSecrets,
				Tolerance: 5 * time.Minute,
				Dedupe:    dedupeStore,
				DedupeTTL: 10 * time.Minute,
			})).
			Summary("Ingest and relay signed inbound webhooks").
			Tags("Ingest").
			Response(401, "Invalid webhook signature").
			Response(409, "Duplicate webhook replay detected")
	})

	reg := metrics.NewMetrics()
	traceStore := trace.NewMemoryStore(500)
	obs := observe.NewCollector(traceStore)
	trace.SetRecorder(obs)
	setGlobalFalse := false

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		trace.Module(trace.ModuleOptions{Store: traceStore, MountAPI: true, SetGlobal: false}),
		metrics.Module(reg),
		observe.Module(observe.ModuleOptions{Collector: obs, SetGlobal: &setGlobalFalse}),
		forest.NewModule("management").Controllers(mgmtCtrl),
		forest.NewModule("ingest").SkipGlobalPrefix().Controllers(ingestCtrl),
	},
		forest.WithName("BarkHook"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "BarkHook Webhook Relay API",
			Version:     "1.0.0",
			Description: "Svix-style inbound webhook verifier and outbound delivery relay with retries and SQLite delivery audit log",
		}),
		forest.WithHealthChecks(observe.ORMHealthCheck("sqlite", engine)),
	)

	app.Use(forest.Recover(app.Logger()), forest.RequestID(), forest.Helmet())
	app.UseInterceptors(trace.Interceptor(), metrics.Interceptor(reg))

	if err := app.Init(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	return &BarkHookApp{
		App:        app,
		Engine:     engine,
		SQLDB:      sqlDB,
		Endpoints:  epRepo,
		Deliveries: delivRepo,
		Dispatcher: dispatcher,
		Dedupe:     dedupeStore,
	}, nil
}

// Close shuts down BarkHook and closes SQLite.
func (b *BarkHookApp) Close(ctx context.Context) error {
	_ = b.App.Close(ctx)
	return b.SQLDB.Close()
}
