package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/cqrs"
	"github.com/nuulabhq/goforest/events"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/orm"
	"github.com/nuulabhq/goforest/trace"
)

/* ───────────────────────── Domain Entities ───────────────────────── */

type Device struct {
	orm.Model
	Serial   string  `orm:"unique,notNull,index" json:"serial"`
	APIKey   string  `orm:"unique,notNull,index" json:"api_key" serialize:"-"`
	LastTemp float64 `orm:"notNull,default:0" json:"last_temp"`
	Status   string  `orm:"notNull,default:'online'" json:"status"` // online | overheating | offline
}

func (Device) TableName() string { return "devices" }

func (d Device) ToPrincipal() *auth.Principal {
	return &auth.Principal{
		Subject: d.Serial,
		Roles:   []string{"device"},
		Meta:    map[string]any{"device_id": d.ID, "serial": d.Serial},
	}
}

type TelemetryAlert struct {
	orm.Model
	DeviceID int64  `orm:"notNull,index,fk:devices(id),onDelete:CASCADE" json:"device_id"`
	Severity string `orm:"notNull" json:"severity"` // warning | critical
	Message  string `orm:"notNull" json:"message"`
}

func (TelemetryAlert) TableName() string { return "telemetry_alerts" }

var (
	ColDeviceAPIKey  = orm.Column[string]("api_key")
	ColAlertDeviceID = orm.Column[int64]("device_id")
)

/* ───────────────────────── CQRS Commands, Queries & Events ───────────────────────── */

type IngestTelemetryCmd struct {
	DeviceID    int64
	Serial      string
	Temperature float64
}

type IngestTelemetryRes struct {
	DeviceID    int64   `json:"device_id"`
	Serial      string  `json:"serial"`
	Temperature float64 `json:"temperature"`
	Status      string  `json:"status"`
	AlertFired  bool    `json:"alert_fired"`
}

type ListAlertsQuery struct {
	DeviceID int64
}

type AlertEventPayload struct {
	DeviceID    int64   `json:"device_id"`
	Serial      string  `json:"serial"`
	Severity    string  `json:"severity"`
	Message     string  `json:"message"`
	Temperature float64 `json:"temperature"`
}

/* ───────────────────────── SSE Alert Fan-Out Hub ───────────────────────── */

type alertSSEHub struct {
	mu   sync.Mutex
	subs map[chan forest.SSEEvent]struct{}
}

func newAlertSSEHub() *alertSSEHub {
	return &alertSSEHub{subs: make(map[chan forest.SSEEvent]struct{})}
}

func (h *alertSSEHub) Subscribe() chan forest.SSEEvent {
	ch := make(chan forest.SSEEvent, 32)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *alertSSEHub) Unsubscribe(ch chan forest.SSEEvent) {
	h.mu.Lock()
	delete(h.subs, ch)
	h.mu.Unlock()
	close(ch)
}

func (h *alertSSEHub) Broadcast(alert TelemetryAlert) {
	raw, _ := json.Marshal(alert)
	ev := forest.SSEEvent{
		ID:    fmt.Sprintf("%d", alert.ID),
		Event: "alert",
		Data:  string(raw),
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

/* ───────────────────────── DTOs & App ───────────────────────── */

type RegisterDeviceReq struct {
	Serial string `json:"serial" validate:"required,min=3"`
}

type TelemetryPingReq struct {
	Temperature float64 `json:"temperature" validate:"required"`
}

type EvergreenIoTApp struct {
	App       *forest.App
	Engine    *orm.Engine
	SQLDB     *sql.DB
	Devices   *orm.Repository[Device]
	Alerts    *orm.Repository[TelemetryAlert]
	WSGateway *forest.WSGateway
	EventBus  *events.Bus
	SSEHub    *alertSSEHub
}

func randomHexKey(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return "evg_" + hex.EncodeToString(b)
}

func NewEvergreenIoTApp(ctx context.Context, sqliteDSN string) (*EvergreenIoTApp, error) {
	if sqliteDSN == "" {
		sqliteDSN = fmt.Sprintf("file:evergreeniot_%d?mode=memory&cache=shared", time.Now().UnixNano())
	}

	sqlDB, err := sql.Open("sqlite", sqliteDSN)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if _, err := sqlDB.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("enable foreign_keys: %w", err)
	}

	engine := orm.NewSQL(sqlDB, orm.SQLiteDialect{})
	if err := engine.AutoMigrate(ctx, Device{}, TelemetryAlert{}); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("auto-migrate: %w", err)
	}
	if rep, err := engine.VerifyModels(ctx, Device{}, TelemetryAlert{}); err != nil || rep.Err() != nil {
		_ = sqlDB.Close()
		if err != nil {
			return nil, err
		}
		return nil, rep.Err()
	}

	deviceRepo := orm.NewRepository[Device](engine)
	alertRepo := orm.NewRepository[TelemetryAlert](engine)
	sseHub := newAlertSSEHub()

	// Device API-Key Strategy (supports X-API-Key header & api_key query param for WebSocket)
	apiKeyStrat := auth.NewAPIKeyStrategy(auth.APIKeyStrategyConfig{
		Name:       "api-key",
		HeaderName: "X-API-Key",
		QueryParam: "api_key",
		Validate: func(c *forest.Ctx, key string) (any, error) {
			dev, err := deviceRepo.Query().Filter(ColDeviceAPIKey.Eq(key)).First(c.Context())
			if err != nil {
				return nil, fmt.Errorf("invalid device api key")
			}
			return *dev, nil
		},
	})

	// WebSocket Gateway authorizing presence-fleet:all
	gw := forest.NewWSGateway(
		forest.WithWSChannelAuth(func(client *forest.WSClient, room string) (any, bool) {
			if room == "presence-fleet:all" {
				dev, ok := auth.User[Device](client.Ctx)
				if !ok {
					return nil, false
				}
				return map[string]any{"device_id": dev.ID, "serial": dev.Serial}, true
			}
			return nil, false
		}),
	)

	// Telemetry & Device API Controller
	iotMod := forest.NewModule("iot").Controllers(func(cmdBus *cqrs.CommandBus, queryBus *cqrs.QueryBus) forest.Controller {
		return forest.ControllerFunc(func(r *forest.Router) {
			r.POST("/devices", forest.Handle(func(c *forest.Ctx, req RegisterDeviceReq) (map[string]any, error) {
				dev := Device{
					Serial:   req.Serial,
					APIKey:   randomHexKey(16),
					LastTemp: 0,
					Status:   "online",
				}
				if err := deviceRepo.Create(c.Context(), &dev); err != nil {
					return nil, forest.Conflict("device serial already registered")
				}
				return map[string]any{
					"id":      dev.ID,
					"serial":  dev.Serial,
					"api_key": dev.APIKey,
					"status":  dev.Status,
				}, nil
			})).Summary("Register an IoT fleet device").Tags("Devices")

			// High-throughput telemetry ingestion protected by APIKeyStrategy + forest.Throttle
			teleGroup := r.Group("/telemetry", forest.Throttle(forest.ThrottleTier{
				Name:   "telemetry-burst",
				Limit:  500,
				Window: time.Minute,
				KeyFunc: func(c *forest.Ctx) string {
					if k := c.Header("X-API-Key"); k != "" {
						return k
					}
					return c.ClientIP()
				},
			}))
			teleGroup.POST("/ping", forest.Handle(func(c *forest.Ctx, req TelemetryPingReq) (IngestTelemetryRes, error) {
				dev, ok := auth.User[Device](c)
				if !ok {
					return IngestTelemetryRes{}, forest.Unauthorized("device not authenticated")
				}
				return cqrs.Execute[IngestTelemetryCmd, IngestTelemetryRes](c.Context(), cmdBus, IngestTelemetryCmd{
					DeviceID:    dev.ID,
					Serial:      dev.Serial,
					Temperature: req.Temperature,
				})
			})).Guards(auth.AuthGuard("api-key")).Summary("Ingest live device telemetry ping via CQRS").Tags("Telemetry")

			// Tight rate-limited diagnostic endpoint to verify 429 enforcement cleanly
			diagGroup := r.Group("/diagnostics", forest.Throttle(forest.ThrottleTier{
				Name:   "diag-strict",
				Limit:  2,
				Window: time.Minute,
				KeyFunc: func(c *forest.Ctx) string {
					return c.Header("X-API-Key")
				},
			}))
			diagGroup.GET("/ping", func(c *forest.Ctx) error {
				return c.OK(map[string]any{"pong": true})
			}).Guards(auth.AuthGuard("api-key")).Summary("Rate-limited diagnostic ping").Tags("Telemetry")

			r.GET("/alerts", func(c *forest.Ctx) error {
				dev, ok := auth.User[Device](c)
				if !ok {
					return forest.Unauthorized("device not authenticated")
				}
				alerts, err := cqrs.Ask[ListAlertsQuery, []TelemetryAlert](c.Context(), queryBus, ListAlertsQuery{
					DeviceID: dev.ID,
				})
				if err != nil {
					return err
				}
				return c.OK(map[string]any{
					"count":  len(alerts),
					"alerts": alerts,
				})
			}).Guards(auth.AuthGuard("api-key")).Summary("List persisted telemetry alerts via CQRS QueryBus").Tags("Alerts")

			r.GET("/alerts/stream", func(c *forest.Ctx) error {
				stream, err := c.SSE()
				if err != nil {
					return err
				}
				ch := sseHub.Subscribe()
				defer sseHub.Unsubscribe(ch)
				_ = stream.SendEvent(forest.SSEEvent{ID: "init", Event: "connected", Data: "fleet-alerts"})
				return stream.StreamChannel(c.Context(), ch, 15*time.Second)
			}).Summary("Real-time fleet alerts SSE stream").Tags("Alerts")
		})
	})

	realtimeMod := forest.NewModule("realtime").SkipGlobalPrefix().Controllers(forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/ws", gw.Handler()).
			Guards(auth.AuthGuard("api-key")).
			Summary("Fleet presence WebSocket gateway").Tags("Realtime")
	}))

	traceStore := trace.NewMemoryStore(500)
	obs := observe.NewCollector(traceStore)
	trace.SetRecorder(obs)
	setGlobalFalse := false

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		events.Module(),
		cqrs.Module(),
		auth.PassportModule(apiKeyStrat),
		trace.Module(trace.ModuleOptions{Store: traceStore, MountAPI: true, SetGlobal: false}),
		observe.Module(observe.ModuleOptions{Collector: obs, SetGlobal: &setGlobalFalse}),
		iotMod,
		realtimeMod,
	},
		forest.WithName("EvergreenIoT"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api/v1"),
		forest.WithOpenAPI(forest.OpenAPIConfig{Title: "EvergreenIoT Fleet Telemetry Platform API"}),
		forest.WithHealthChecks(observe.ORMHealthCheck("sqlite", engine)),
	)

	app.Use(forest.Recover(app.Logger()), forest.RequestID(), forest.Helmet())
	app.UseInterceptors(trace.Interceptor())

	if err := app.Init(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	// Wire CQRS handlers & wildcard EventBus listener
	cmdBus := forest.MustResolve[*cqrs.CommandBus](app.Container())
	queryBus := forest.MustResolve[*cqrs.QueryBus](app.Container())
	evBus := forest.MustResolve[*events.Bus](app.Container())

	cqrs.RegisterCommand(cmdBus, func(cCtx context.Context, cmd IngestTelemetryCmd) (IngestTelemetryRes, error) {
		dev, err := deviceRepo.FindByID(cCtx, cmd.DeviceID)
		if err != nil {
			return IngestTelemetryRes{}, err
		}
		dev.LastTemp = cmd.Temperature
		alertFired := false
		if cmd.Temperature > 80.0 {
			dev.Status = "overheating"
			alertFired = true
		} else {
			dev.Status = "online"
		}
		if err := deviceRepo.Update(cCtx, dev); err != nil {
			return IngestTelemetryRes{}, err
		}
		if alertFired {
			severity := "warning"
			topic := "telemetry.alert.high_temp"
			if cmd.Temperature >= 90.0 {
				severity = "critical"
				topic = "telemetry.alert.overheat"
			}
			_ = evBus.Emit(cCtx, topic, AlertEventPayload{
				DeviceID:    dev.ID,
				Serial:      dev.Serial,
				Severity:    severity,
				Message:     fmt.Sprintf("Device %s overheating at %.1fC", dev.Serial, cmd.Temperature),
				Temperature: cmd.Temperature,
			})
		}
		return IngestTelemetryRes{
			DeviceID:    dev.ID,
			Serial:      dev.Serial,
			Temperature: dev.LastTemp,
			Status:      dev.Status,
			AlertFired:  alertFired,
		}, nil
	})

	cqrs.RegisterQuery(queryBus, func(qCtx context.Context, q ListAlertsQuery) ([]TelemetryAlert, error) {
		return alertRepo.Query().Filter(ColAlertDeviceID.Eq(q.DeviceID)).OrderBy("id", orm.Asc).All(qCtx)
	})

	// Wildcard listener `telemetry.alert.*`: persists alert to SQLite AND pushes live to WS + SSE!
	events.OnTyped(evBus, "telemetry.alert.*", func(eCtx context.Context, p AlertEventPayload) error {
		alert := TelemetryAlert{
			DeviceID: p.DeviceID,
			Severity: p.Severity,
			Message:  p.Message,
		}
		if err := alertRepo.Create(eCtx, &alert); err != nil {
			return err
		}
		gw.To("presence-fleet:all").Emit("telemetry:alert", alert)
		sseHub.Broadcast(alert)
		return nil
	})

	return &EvergreenIoTApp{
		App:       app,
		Engine:    engine,
		SQLDB:     sqlDB,
		Devices:   deviceRepo,
		Alerts:    alertRepo,
		WSGateway: gw,
		EventBus:  evBus,
		SSEHub:    sseHub,
	}, nil
}

func (ei *EvergreenIoTApp) Close(ctx context.Context) error {
	_ = ei.App.Close(ctx)
	return ei.SQLDB.Close()
}
