package main

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/cqrs"
	"github.com/nuulabhq/goforest/events"
	"github.com/nuulabhq/goforest/flags"
	"github.com/nuulabhq/goforest/graphql"
	"github.com/nuulabhq/goforest/i18n"
	"github.com/nuulabhq/goforest/mail"
	"github.com/nuulabhq/goforest/metrics"
	"github.com/nuulabhq/goforest/notify"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/orm"
	"github.com/nuulabhq/goforest/storage"
	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/webhook"
)

// AppConfig configures a TimberDesk instance (real SQLite file or :memory: for tests).
type AppConfig struct {
	SQLiteDSN     string
	StorageDir    string
	JWTSecret     string
	URLSecret     string
	WebhookSecret string
	MailDriver    mail.Driver
}

// TimberDeskApp bundles the initialized Forest App plus handles for tests/benchmarks.
type TimberDeskApp struct {
	App        *forest.App
	Engine     *orm.Engine
	SQLDB      *sql.DB
	FakeMail   *mail.FakeDriver
	Inbox      *notify.MemoryInboxStore
	Flags      *flags.Manager
	WSGateway  *forest.WSGateway
	WebhookSec string
}

// NewTimberDeskApp wires the entire production-grade multi-tenant SaaS Helpdesk & Billing app.
func NewTimberDeskApp(ctx context.Context, cfg AppConfig) (*TimberDeskApp, error) {
	if cfg.SQLiteDSN == "" {
		cfg.SQLiteDSN = "file:timberdesk?mode=memory&cache=shared"
	}
	if cfg.JWTSecret == "" {
		cfg.JWTSecret = "timberdesk-jwt-secret-32-bytes-ok!"
	}
	if cfg.URLSecret == "" {
		cfg.URLSecret = "timberdesk-signed-url-secret-key!"
	}
	if cfg.WebhookSecret == "" {
		cfg.WebhookSecret = "whsec_dGltYmVyZGVzay13ZWJob29rLXNlY3JldA=="
	}

	sqlDB, err := sql.Open("sqlite", cfg.SQLiteDSN)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// Keep SQLite single-writer safe under high concurrency + enforce real SQL FOREIGN KEYs!
	sqlDB.SetMaxOpenConns(1)
	if _, err := sqlDB.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("enable foreign_keys: %w", err)
	}

	engine := orm.NewSQL(sqlDB, orm.SQLiteDialect{}, orm.WithSlowQueryThreshold(200*time.Millisecond)).Use(
		orm.LintMiddleware(orm.LintConfig{
			DisallowUnboundedSelect: true,
			DisallowUnscopedWrite:   true,
			DisallowSelectStar:      true,
			Strict:                  true,
		}),
		orm.BudgetMiddleware(orm.BudgetConfig{
			MaxQueriesPerContext: 30,
			MaxDuration:          500 * time.Millisecond,
			Strict:               false,
		}),
	)

	models := []any{Tenant{}, User{}, Ticket{}, Comment{}, Attachment{}, Invoice{}}
	if err := engine.AutoMigrate(ctx, models...); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("auto-migrate: %w", err)
	}
	// Prisma 8-style live DB Data Contract verification at startup!
	report, err := engine.VerifyModels(ctx, models...)
	if err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("verify models: %w", err)
	}
	if err := report.Err(); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	// Core services
	jwtSvc, err := auth.NewJWT(auth.JWTConfig{Secret: cfg.JWTSecret, Issuer: "timberdesk", TTL: time.Hour})
	if err != nil {
		return nil, err
	}
	refreshMgr := auth.NewRefreshTokenManager(nil, 30*24*time.Hour)
	cacheStore := cache.NewMemory(cache.MemoryConfig{MaxEntries: 2048})

	var disk storage.Disk
	if cfg.StorageDir != "" {
		local, err := storage.NewLocalDisk(cfg.StorageDir, "/storage", cfg.URLSecret)
		if err != nil {
			return nil, err
		}
		disk = local
	} else {
		disk = storage.NewMemoryDisk("/storage", cfg.URLSecret)
	}
	storageMgr := storage.NewManager(disk)

	var fakeMail *mail.FakeDriver
	mailDriver := cfg.MailDriver
	if mailDriver == nil {
		fakeMail = mail.NewFakeDriver()
		mailDriver = fakeMail
	}
	mailer := mail.New(mailDriver, "support@timberdesk.dev")
	inbox := notify.NewMemoryInboxStore()

	// WebSocket Gateway with presence-tenant:<id> auth
	gw := forest.NewWSGateway(
		forest.WithWSChannelAuth(func(client *forest.WSClient, room string) (any, bool) {
			if strings.HasPrefix(room, "presence-tenant:") {
				u, ok := auth.User[User](client.Ctx)
				if !ok {
					return nil, false
				}
				want := "presence-tenant:" + strconv.FormatInt(u.TenantID, 10)
				if room != want {
					return nil, false
				}
				return map[string]any{"user_id": u.ID, "name": u.Name}, true
			}
			return nil, false
		}),
	)

	notifier := notify.NewDispatcher(
		notify.NewMailChannel(mailer),
		notify.NewDatabaseChannel(inbox),
		notify.NewWebhookChannel(),
		notify.NewRealtimeChannel(gw),
	)

	flagMgr := flags.NewManager(nil)
	_ = flagMgr.Define(ctx, flags.Rule{Key: "ai-triage", Enabled: false})

	bundle := i18n.NewBundle("en").
		AddLocale("en", map[string]any{
			"auth":    map[string]any{"welcome": "Welcome back, {name}!"},
			"tickets": map[string]any{"count": "no tickets|1 ticket|:count tickets"},
		}).
		AddLocale("es", map[string]any{
			"auth":    map[string]any{"welcome": "¡Bienvenido de nuevo, {name}!"},
			"tickets": map[string]any{"count": "sin tickets|1 ticket|:count tickets"},
		})

	tenantRepo := orm.NewRepository[Tenant](engine)
	userRepo := orm.NewRepository[User](engine)
	ticketRepo := orm.NewRepository[Ticket](engine)
	commentRepo := orm.NewRepository[Comment](engine)
	attachRepo := orm.NewRepository[Attachment](engine)
	invoiceRepo := orm.NewRepository[Invoice](engine)

	// Passport Strategies (Local + JWT + Tenant API Key)
	localStrat := auth.NewLocalStrategy(auth.LocalStrategyConfig{
		Validate: func(c *forest.Ctx, username, password string) (any, error) {
			u, err := userRepo.Query().Filter(ColUserEmail.Eq(strings.ToLower(username))).First(c.Context())
			if err != nil {
				return nil, fmt.Errorf("invalid email or password")
			}
			if !auth.VerifyPassword(password, u.PasswordHash) {
				return nil, fmt.Errorf("invalid email or password")
			}
			return *u, nil
		},
	})
	jwtStrat := auth.NewJWTStrategy(auth.JWTStrategyConfig{
		Verifier: jwtSvc,
		Extractor: auth.ChainExtractors(
			auth.FromBearer(),
			auth.FromCookie("access_token"),
			auth.FromQuery("token"),
		),
		Validate: func(c *forest.Ctx, claims *auth.Claims) (any, error) {
			u, err := userRepo.Query().Filter(ColUserEmail.Eq(claims.Subject)).First(c.Context())
			if err != nil {
				return nil, fmt.Errorf("user not found")
			}
			return *u, nil
		},
	})
	apiKeyStrat := auth.NewAPIKeyStrategy(auth.APIKeyStrategyConfig{
		Validate: func(c *forest.Ctx, key string) (any, error) {
			t, err := tenantRepo.Query().Filter(ColTenantAPIKey.Eq(key)).First(c.Context())
			if err != nil {
				return nil, fmt.Errorf("invalid tenant API key")
			}
			u, err := userRepo.Query().WhereEq("tenant_id", t.ID).OrderBy("id", orm.Asc).First(c.Context())
			if err != nil {
				return nil, fmt.Errorf("tenant has no users")
			}
			return *u, nil
		},
	})

	// Shared Observability & Metrics
	reg := metrics.NewMetrics()
	traceStore := trace.NewMemoryStore(500)
	obs := observe.NewCollector(traceStore)
	trace.SetRecorder(obs)

	// Domain Modules
	authMod := forest.NewModule("auth").Controllers(&AuthController{
		engine:     engine,
		tenants:    tenantRepo,
		users:      userRepo,
		jwtSvc:     jwtSvc,
		refreshMgr: refreshMgr,
		mailer:     mailer,
		urlSecret:  cfg.URLSecret,
	})

	ticketsMod := forest.NewModule("tickets").Controllers(func(cmdBus *cqrs.CommandBus, queryBus *cqrs.QueryBus) forest.Controller {
		return &TicketsController{
			tickets:     ticketRepo,
			comments:    commentRepo,
			attachments: attachRepo,
			disk:        disk,
			cmdBus:      cmdBus,
			queryBus:    queryBus,
			cacheStore:  cacheStore,
			urlSecret:   cfg.URLSecret,
		}
	})

	billingMod := forest.NewModule("billing").SkipGlobalPrefix().Controllers(&BillingController{
		engine:        engine,
		tenants:       tenantRepo,
		invoices:      invoiceRepo,
		webhookSecret: cfg.WebhookSecret,
		dedupe:        webhook.NewMemoryDedupeStore(),
		flagMgr:       flagMgr,
	})

	inboxMod := forest.NewModule("inbox").Controllers(&InboxController{inbox: inbox})

	realtimeMod := forest.NewModule("realtime").SkipGlobalPrefix().Controllers(forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/ws", gw.Handler()).
			Version(forest.VersionNeutral).
			Guards(auth.AuthGuard("jwt", "api-key")).
			Summary("Tenant realtime WebSocket gateway").Tags("Realtime")
	}))

	gqlMod := graphql.Module(graphql.ModuleOptions{
		Path:               "/graphql",
		UseHTTPStatusCodes: true,
		Plugins:            []graphql.Plugin{graphql.TimingPlugin{}},
		Resolvers: []any{
			func(cmdBus *cqrs.CommandBus) graphql.Resolver {
				return &TimberDeskGraphQLResolver{tickets: ticketRepo, users: userRepo, cmdBus: cmdBus}
			},
		},
	})

	setGlobalFalse := false
	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		cache.Module(cacheStore),
		events.Module(),
		cqrs.Module(),
		storage.Module(storageMgr),
		mail.Module(mailer),
		notify.Module(notifier),
		flags.Module(flagMgr),
		i18n.Module(bundle),
		auth.PassportModule(localStrat, jwtStrat, apiKeyStrat),
		trace.Module(trace.ModuleOptions{Store: traceStore, MountAPI: true, SetGlobal: false}),
		metrics.Module(reg),
		observe.Module(observe.ModuleOptions{Collector: obs, SetGlobal: &setGlobalFalse}),
		authMod,
		ticketsMod,
		billingMod,
		inboxMod,
		realtimeMod,
		gqlMod,
	},
		forest.WithName("TimberDesk"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithVersioning(forest.VersioningConfig{
			Type:           forest.VersionURI,
			Prefix:         "v",
			DefaultVersion: "1",
		}),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "TimberDesk SaaS Helpdesk API",
			Version:     "1.0.0",
			Description: "Multi-tenant Helpdesk & Billing platform built on Forest",
		}),
		forest.WithHealthChecks(
			observe.ORMHealthCheck("sqlite", engine),
			forest.MemoryHealthCheck(512<<20),
			forest.GoroutineHealthCheck(5000),
		),
	)

	app.Use(
		forest.Recover(app.Logger()),
		forest.RequestID(),
		forest.Helmet(),
		forest.CORS(forest.DefaultCORSConfig()),
		forest.Compress(forest.CompressConfig{MinSize: 256}),
		bundle.Middleware(),
		func(next forest.HandlerFunc) forest.HandlerFunc {
			return func(c *forest.Ctx) error {
				bCtx, _ := orm.WithQueryBudget(c.Context())
				c.WithContext(bCtx)
				return next(c)
			}
		},
	)
	app.UseInterceptors(
		trace.Interceptor(),
		metrics.Interceptor(reg),
	)

	if err := app.Init(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	// Wire CQRS handlers & Sagas once DI buses are initialized
	cmdBus := forest.MustResolve[*cqrs.CommandBus](app.Container())
	queryBus := forest.MustResolve[*cqrs.QueryBus](app.Container())
	sagaBus := forest.MustResolve[*cqrs.SagaBus](app.Container())
	evBus := forest.MustResolve[*events.Bus](app.Container())
	wireTicketCQRSAndSagas(cmdBus, queryBus, sagaBus, evBus, ticketRepo, userRepo, notifier)

	return &TimberDeskApp{
		App:        app,
		Engine:     engine,
		SQLDB:      sqlDB,
		FakeMail:   fakeMail,
		Inbox:      inbox,
		Flags:      flagMgr,
		WSGateway:  gw,
		WebhookSec: cfg.WebhookSecret,
	}, nil
}

// Close shuts down the app and closes SQLite cleanly.
func (td *TimberDeskApp) Close(ctx context.Context) error {
	_ = td.App.Close(ctx)
	return td.SQLDB.Close()
}
