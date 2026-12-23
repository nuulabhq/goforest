package main

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/flags"
	"github.com/nuulabhq/goforest/metrics"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/orm"
	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/webhook"
)

/* ───────────────────────── Entities & DTOs ───────────────────────── */

// FlagAudit records every feature flag mutation in SQLite for compliance & rollback audits.
type FlagAudit struct {
	orm.Model
	FlagKey string `orm:"notNull,index" json:"flag_key"`
	Action  string `orm:"notNull" json:"action"`
	Actor   string `orm:"notNull" json:"actor"`
	Details string `orm:"notNull" json:"details"`
}

func (FlagAudit) TableName() string { return "flag_audits" }

// Principal represents an authenticated control-plane operator (JWT user or API key service).
type Principal struct {
	Actor    string `json:"actor"`
	Strategy string `json:"strategy"`
}

// UpsertFlagReq creates or updates a feature flag rule.
type UpsertFlagReq struct {
	Key            string   `json:"key,omitempty"`
	Enabled        bool     `json:"enabled"`
	RolloutPct     int      `json:"rollout_pct,omitempty" validate:"gte=0,lte=100"`
	AllowKeys      []string `json:"allow_keys,omitempty"`
	DenyKeys       []string `json:"deny_keys,omitempty"`
	EnterpriseOnly bool     `json:"enterprise_only,omitempty"`
}

// EvaluateReq evaluates a feature flag for a subject with optional attributes.
type EvaluateReq struct {
	SubjectKey string         `json:"subject_key" validate:"required"`
	Attributes map[string]any `json:"attributes,omitempty"`
}

// SubscriberReq registers an outbound webhook listener for flag change notifications.
type SubscriberReq struct {
	URL    string `json:"url" validate:"required"`
	Secret string `json:"secret,omitempty"`
}

type webhookSubscriber struct {
	URL    string
	Secret string
}

/* ───────────────────────── App Configuration & Wiring ───────────────────────── */

// AppConfig configures CanopyFlags.
type AppConfig struct {
	SQLiteDSN     string
	JWTSecret     string
	APIKeys       map[string]string // api_key -> actor name
	WebhookSecret string
}

// CanopyFlagsApp bundles the Forest application and control-plane services.
type CanopyFlagsApp struct {
	App        *forest.App
	Engine     *orm.Engine
	SQLDB      *sql.DB
	Flags      *flags.Manager
	Audits     *orm.Repository[FlagAudit]
	JWT        *auth.JWT
	Dispatcher *webhook.Dispatcher
	WebhookSec string
}

// NewCanopyFlagsApp wires the standalone CanopyFlags Feature Flag & Experimentation Control Plane.
func NewCanopyFlagsApp(ctx context.Context, cfg AppConfig) (*CanopyFlagsApp, error) {
	if cfg.SQLiteDSN == "" {
		cfg.SQLiteDSN = fmt.Sprintf("file:canopyflags_%d?mode=memory&cache=shared", time.Now().UnixNano())
	}
	if cfg.JWTSecret == "" {
		cfg.JWTSecret = "canopyflags-jwt-secret-key-32-ok!"
	}
	if cfg.WebhookSecret == "" {
		cfg.WebhookSecret = "whsec_Y2Fub3B5ZmxhZ3Mtd2ViaG9vay1zZWNyZXQ="
	}
	if len(cfg.APIKeys) == 0 {
		cfg.APIKeys = map[string]string{
			"cf_live_ci_service_key": "ci-deployer",
		}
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
	if err := engine.AutoMigrate(ctx, FlagAudit{}); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("auto-migrate: %w", err)
	}
	if rep, err := engine.VerifyModels(ctx, FlagAudit{}); err != nil || rep.Err() != nil {
		_ = sqlDB.Close()
		if err != nil {
			return nil, fmt.Errorf("verify models: %w", err)
		}
		return nil, rep.Err()
	}

	auditRepo := orm.NewRepository[FlagAudit](engine)
	flagStore := flags.NewMemoryStore()
	flagMgr := flags.NewManager(flagStore)

	// Pre-register a dynamic-resolver experiment flag checking enterprise plan attribute
	_ = flagMgr.Define(ctx, flags.Rule{
		Key:     "enterprise-ai-copilot",
		Enabled: false,
		Resolver: func(_ context.Context, subj flags.Subject) (bool, error) {
			if subj.Attributes != nil {
				if plan, ok := subj.Attributes["plan"].(string); ok && strings.EqualFold(plan, "enterprise") {
					return true, nil
				}
			}
			return false, nil
		},
	})

	jwtSvc, err := auth.NewJWT(auth.JWTConfig{
		Secret: cfg.JWTSecret,
		Issuer: "canopyflags",
		TTL:    time.Hour,
	})
	if err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	jwtStrat := auth.NewJWTStrategy(auth.JWTStrategyConfig{
		Verifier: jwtSvc,
		Validate: func(_ *forest.Ctx, claims *auth.Claims) (any, error) {
			if claims.Subject == "" {
				return nil, fmt.Errorf("missing jwt subject")
			}
			return Principal{Actor: claims.Subject, Strategy: "jwt"}, nil
		},
	})
	apiKeyStrat := auth.NewAPIKeyStrategy(auth.APIKeyStrategyConfig{
		Validate: func(_ *forest.Ctx, key string) (any, error) {
			actor, ok := cfg.APIKeys[key]
			if !ok {
				return nil, fmt.Errorf("invalid api key")
			}
			return Principal{Actor: actor, Strategy: "api-key"}, nil
		},
	})

	dispatcher := webhook.NewDispatcher(webhook.DispatcherConfig{
		Secret:       cfg.WebhookSecret,
		MaxRetries:   2,
		InitialDelay: 10 * time.Millisecond,
		Timeout:      3 * time.Second,
	})

	var subMu sync.RWMutex
	var subscribers []webhookSubscriber

	notifySubscribers := func(nCtx context.Context, event string, payload map[string]any) int {
		subMu.RLock()
		list := append([]webhookSubscriber(nil), subscribers...)
		subMu.RUnlock()

		delivered := 0
		for _, sub := range list {
			rec, err := dispatcher.Dispatch(nCtx, webhook.OutgoingWebhook{
				URL:     sub.URL,
				Event:   event,
				Secret:  sub.Secret,
				Payload: payload,
			})
			if err == nil && rec != nil && rec.Delivered {
				delivered++
			}
		}
		return delivered
	}

	applyFlagRule := func(c *forest.Ctx, key string, action string, req UpsertFlagReq) (flags.Rule, FlagAudit, int, error) {
		p, _ := auth.User[Principal](c)
		if p.Actor == "" {
			p.Actor = "system"
		}
		rule := flags.Rule{
			Key:        key,
			Enabled:    req.Enabled,
			RolloutPct: req.RolloutPct,
			AllowKeys:  req.AllowKeys,
			DenyKeys:   req.DenyKeys,
		}
		if req.EnterpriseOnly {
			rule.Resolver = func(_ context.Context, subj flags.Subject) (bool, error) {
				if subj.Attributes != nil {
					if plan, ok := subj.Attributes["plan"].(string); ok && strings.EqualFold(plan, "enterprise") {
						return true, nil
					}
				}
				return false, nil
			}
		}
		if err := flagMgr.Define(c.Context(), rule); err != nil {
			return flags.Rule{}, FlagAudit{}, 0, err
		}

		audit := FlagAudit{
			FlagKey: key,
			Action:  action,
			Actor:   p.Actor,
			Details: fmt.Sprintf("enabled=%t rollout=%d allow=%d deny=%d strategy=%s", rule.Enabled, rule.RolloutPct, len(rule.AllowKeys), len(rule.DenyKeys), p.Strategy),
		}
		if err := auditRepo.Create(c.Context(), &audit); err != nil {
			return flags.Rule{}, FlagAudit{}, 0, err
		}

		notified := notifySubscribers(c.Context(), "flag."+action, map[string]any{
			"flag_key":    key,
			"action":      action,
			"actor":       p.Actor,
			"enabled":     rule.Enabled,
			"rollout_pct": rule.RolloutPct,
			"audit_id":    audit.ID,
		})
		return rule, audit, notified, nil
	}

	guard := auth.AuthGuard("jwt", "api-key")

	ctrl := forest.ControllerFunc(func(r *forest.Router) {
		// VersionNeutral health/status route accessible regardless of X-API-Version
		r.GET("/status", func(c *forest.Ctx) error {
			rules, _ := flagStore.List(c.Context())
			return c.OK(map[string]any{
				"service":    "CanopyFlags",
				"status":     "ok",
				"flag_count": len(rules),
			})
		}).Version(forest.VersionNeutral).Summary("Version-neutral control plane status").Tags("Health")

		// v1 Flag endpoints (X-API-Version: 1)
		r.POST("/flags", func(c *forest.Ctx) error {
			var req UpsertFlagReq
			if err := c.BindJSON(&req); err != nil {
				return err
			}
			key := strings.TrimSpace(req.Key)
			if key == "" {
				return forest.BadRequest("flag key is required")
			}
			rule, audit, notified, err := applyFlagRule(c, key, "created", req)
			if err != nil {
				return err
			}
			return c.Created(map[string]any{
				"api_version": "1",
				"key":         rule.Key,
				"enabled":     rule.Enabled,
				"rollout_pct": rule.RolloutPct,
				"audit_id":    audit.ID,
				"notified":    notified,
			})
		}).Version("1").Guards(guard).Summary("Create feature flag (v1)").Tags("Flags")

		r.PUT("/flags/:key", func(c *forest.Ctx) error {
			var req UpsertFlagReq
			if err := c.BindJSON(&req); err != nil {
				return err
			}
			key := c.Param("key")
			rule, audit, notified, err := applyFlagRule(c, key, "updated", req)
			if err != nil {
				return err
			}
			return c.OK(map[string]any{
				"api_version": "1",
				"key":         rule.Key,
				"enabled":     rule.Enabled,
				"rollout_pct": rule.RolloutPct,
				"audit_id":    audit.ID,
				"notified":    notified,
			})
		}).Version("1").Guards(guard).Summary("Update feature flag (v1)").Tags("Flags")

		// v2 Flag endpoints (X-API-Version: 2) with enriched metadata envelope
		r.POST("/flags", func(c *forest.Ctx) error {
			var req UpsertFlagReq
			if err := c.BindJSON(&req); err != nil {
				return err
			}
			key := strings.TrimSpace(req.Key)
			if key == "" {
				return forest.BadRequest("flag key is required")
			}
			rule, audit, notified, err := applyFlagRule(c, key, "created", req)
			if err != nil {
				return err
			}
			return c.Created(map[string]any{
				"api_version": "2",
				"rule":        rule,
				"audit":       audit,
				"webhooks":    map[string]any{"notified": notified},
			})
		}).Version("2").Guards(guard).Summary("Create feature flag (v2)").Tags("Flags")

		r.PUT("/flags/:key", func(c *forest.Ctx) error {
			var req UpsertFlagReq
			if err := c.BindJSON(&req); err != nil {
				return err
			}
			key := c.Param("key")
			rule, audit, notified, err := applyFlagRule(c, key, "updated", req)
			if err != nil {
				return err
			}
			return c.OK(map[string]any{
				"api_version": "2",
				"rule":        rule,
				"audit":       audit,
				"webhooks":    map[string]any{"notified": notified},
			})
		}).Version("2").Guards(guard).Summary("Update feature flag (v2)").Tags("Flags")

		// Evaluation endpoints (v1 & v2)
		r.POST("/flags/:key/evaluate", func(c *forest.Ctx) error {
			var req EvaluateReq
			if err := c.BindJSON(&req); err != nil {
				return err
			}
			key := c.Param("key")
			active := flagMgr.Active(c.Context(), key, flags.Subject{
				Key:        req.SubjectKey,
				Attributes: req.Attributes,
			})
			return c.OK(map[string]any{
				"api_version": "1",
				"key":         key,
				"subject_key": req.SubjectKey,
				"active":      active,
			})
		}).Version("1").Guards(guard).Summary("Evaluate flag (v1)").Tags("Evaluation")

		r.POST("/flags/:key/evaluate", func(c *forest.Ctx) error {
			var req EvaluateReq
			if err := c.BindJSON(&req); err != nil {
				return err
			}
			key := c.Param("key")
			subj := flags.Subject{Key: req.SubjectKey, Attributes: req.Attributes}
			active := flagMgr.Active(c.Context(), key, subj)
			all := flagMgr.All(c.Context(), subj)
			return c.OK(map[string]any{
				"api_version": "2",
				"key":         key,
				"subject_key": req.SubjectKey,
				"active":      active,
				"all_flags":   all,
			})
		}).Version("2").Guards(guard).Summary("Evaluate flag with full snapshot (v2)").Tags("Evaluation")

		// Webhook subscribers & audit logs (version-neutral)
		r.POST("/webhooks/subscribers", func(c *forest.Ctx) error {
			var req SubscriberReq
			if err := c.BindJSON(&req); err != nil {
				return err
			}
			subMu.Lock()
			subscribers = append(subscribers, webhookSubscriber{URL: req.URL, Secret: req.Secret})
			total := len(subscribers)
			subMu.Unlock()
			return c.Created(map[string]any{
				"url":         req.URL,
				"subscribers": total,
			})
		}).Version(forest.VersionNeutral).Guards(guard).Summary("Register flag change webhook subscriber").Tags("Webhooks")

		r.GET("/audits", func(c *forest.Ctx) error {
			q := auditRepo.Query().OrderBy("id", orm.Asc)
			if fk := c.Query("flag_key"); fk != "" {
				q = q.WhereEq("flag_key", fk)
			}
			items, err := q.Limit(100).All(c.Context())
			if err != nil {
				return err
			}
			return c.OK(map[string]any{
				"items": items,
				"count": len(items),
			})
		}).Version(forest.VersionNeutral).Guards(guard).Summary("Query SQLite flag audit log").Tags("Audits")
	})

	reg := metrics.NewMetrics()
	traceStore := trace.NewMemoryStore(500)
	obs := observe.NewCollector(traceStore)
	trace.SetRecorder(obs)
	setGlobalFalse := false

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		flags.Module(flagMgr),
		auth.PassportModule(jwtStrat, apiKeyStrat),
		trace.Module(trace.ModuleOptions{Store: traceStore, MountAPI: true, SetGlobal: false}),
		metrics.Module(reg),
		observe.Module(observe.ModuleOptions{Collector: obs, SetGlobal: &setGlobalFalse}),
		forest.NewModule("canopyflags").Controllers(ctrl),
	},
		forest.WithName("CanopyFlags"),
		forest.WithVersion("2.0.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithVersioning(forest.VersioningConfig{
			Type:           forest.VersionHeader,
			Header:         "X-API-Version",
			DefaultVersion: "1",
		}),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "CanopyFlags Feature Flag Control Plane",
			Version:     "2.0.0",
			Description: "Header-versioned feature flag & experimentation API with multi-strategy Passport auth and signed outbound webhooks",
		}),
		forest.WithHealthChecks(observe.ORMHealthCheck("sqlite", engine)),
	)

	app.Use(forest.Recover(app.Logger()), forest.RequestID(), forest.Helmet())
	app.UseInterceptors(trace.Interceptor(), metrics.Interceptor(reg))

	if err := app.Init(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	return &CanopyFlagsApp{
		App:        app,
		Engine:     engine,
		SQLDB:      sqlDB,
		Flags:      flagMgr,
		Audits:     auditRepo,
		JWT:        jwtSvc,
		Dispatcher: dispatcher,
		WebhookSec: cfg.WebhookSecret,
	}, nil
}

// Close shuts down CanopyFlags and closes SQLite.
func (c *CanopyFlagsApp) Close(ctx context.Context) error {
	_ = c.App.Close(ctx)
	return c.SQLDB.Close()
}
