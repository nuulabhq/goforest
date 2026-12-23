package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/metrics"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/orm"
	"github.com/nuulabhq/goforest/queue"
	"github.com/nuulabhq/goforest/trace"
)

/* ───────────────────────── Entities & DTOs ───────────────────────── */

// ShortLink represents a shortened URL persisted in SQLite.
type ShortLink struct {
	orm.Model
	Code      string `orm:"notNull,unique" json:"code"`
	TargetURL string `orm:"notNull" json:"target_url"`
	Clicks    int64  `orm:"notNull" json:"clicks"`
}

func (ShortLink) TableName() string { return "short_links" }

// CreateLinkReq is the validated payload for shortening a URL.
type CreateLinkReq struct {
	TargetURL string `json:"target_url" validate:"required"`
	Code      string `json:"code,omitempty" validate:"omitempty,min=3,max=32"`
}

type clickEvent struct {
	LinkID int64  `json:"link_id"`
	Code   string `json:"code"`
}

type cachedTarget struct {
	LinkID    int64  `json:"link_id"`
	TargetURL string `json:"target_url"`
}

/* ───────────────────────── App Configuration & Wiring ───────────────────────── */

// AppConfig configures a TwigLink URL Shortener instance.
type AppConfig struct {
	SQLiteDSN      string
	BurstLimit     int
	BurstWindow    time.Duration
	SustainedLimit int
	SustainedWin   time.Duration
	CacheTTL       time.Duration
}

// TwigLinkApp bundles the Forest application and handles for lifecycle and testing.
type TwigLinkApp struct {
	App        *forest.App
	Engine     *orm.Engine
	SQLDB      *sql.DB
	Links      *orm.Repository[ShortLink]
	Cache      *cache.MemoryStore
	Queue      queue.Queue
	stopWorker func()
}

const base62Alphabet = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"

func generateShortCode(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = base62Alphabet[int(b[i])%len(base62Alphabet)]
	}
	return string(b)
}

func validateTargetURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", forest.BadRequest("target_url must be a valid http or https URL")
	}
	return u.String(), nil
}

// NewTwigLinkApp wires the production-grade TwigLink URL Shortener & Click Analytics service.
func NewTwigLinkApp(ctx context.Context, cfg AppConfig) (*TwigLinkApp, error) {
	if cfg.SQLiteDSN == "" {
		cfg.SQLiteDSN = fmt.Sprintf("file:twiglink_%d?mode=memory&cache=shared", time.Now().UnixNano())
	}
	if cfg.BurstLimit <= 0 {
		cfg.BurstLimit = 5
	}
	if cfg.BurstWindow <= 0 {
		cfg.BurstWindow = 10 * time.Second
	}
	if cfg.SustainedLimit <= 0 {
		cfg.SustainedLimit = 60
	}
	if cfg.SustainedWin <= 0 {
		cfg.SustainedWin = time.Minute
	}
	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = 5 * time.Minute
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

	engine := orm.NewSQL(sqlDB, orm.SQLiteDialect{}, orm.WithSlowQueryThreshold(150*time.Millisecond))
	if err := engine.AutoMigrate(ctx, ShortLink{}); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("auto-migrate: %w", err)
	}
	if rep, err := engine.VerifyModels(ctx, ShortLink{}); err != nil || rep.Err() != nil {
		_ = sqlDB.Close()
		if err != nil {
			return nil, fmt.Errorf("verify models: %w", err)
		}
		return nil, rep.Err()
	}

	linkRepo := orm.NewRepository[ShortLink](engine)
	cacheStore := cache.NewMemory(cache.MemoryConfig{MaxEntries: 10000, DefaultTTL: cfg.CacheTTL})
	memQueue := queue.NewMemoryQueue(queue.DefaultConfig())

	// Background async click-counter worker using queue.Queue + atomic ORM Increment
	workerCtx, workerCancel := context.WithCancel(context.Background())
	var workerWG sync.WaitGroup
	workerWG.Add(1)
	go func() {
		defer workerWG.Done()
		for {
			job, err := memQueue.Dequeue(workerCtx, 25*time.Millisecond)
			if err != nil {
				if workerCtx.Err() != nil {
					return
				}
				continue
			}
			if job == nil || job.Type != "clicks.increment" {
				continue
			}
			var evt clickEvent
			if err := json.Unmarshal(job.Payload, &evt); err != nil {
				continue
			}
			_ = linkRepo.Increment(context.Background(), evt.LinkID, "clicks", 1)
		}
	}()

	var stopOnce sync.Once
	stopWorker := func() {
		stopOnce.Do(func() {
			workerCancel()
			workerWG.Wait()
		})
	}

	// Multi-tier rate limiting on link creation (short burst + sustained window)
	createThrottle := forest.Throttle(
		forest.ThrottleTier{
			Name:   "burst",
			Limit:  cfg.BurstLimit,
			Window: cfg.BurstWindow,
		},
		forest.ThrottleTier{
			Name:   "sustained",
			Limit:  cfg.SustainedLimit,
			Window: cfg.SustainedWin,
		},
	)

	// Management REST API (mounted under /api)
	apiCtrl := forest.ControllerFunc(func(r *forest.Router) {
		r.POST("/links", func(c *forest.Ctx) error {
			var req CreateLinkReq
			if err := c.BindJSON(&req); err != nil {
				return err
			}
			targetURL, err := validateTargetURL(req.TargetURL)
			if err != nil {
				return err
			}
			code := strings.TrimSpace(req.Code)
			if code == "" {
				code = generateShortCode(7)
			}
			link := ShortLink{
				Code:      code,
				TargetURL: targetURL,
				Clicks:    0,
			}
			if err := linkRepo.Create(c.Context(), &link); err != nil {
				if strings.Contains(strings.ToLower(err.Error()), "unique") {
					return forest.Conflict("short code %q already exists", code)
				}
				return err
			}
			return c.Created(link)
		}).Use(createThrottle).Summary("Shorten a URL").Tags("Links").Response(201, "Short link created").Response(429, "Rate limit exceeded")

		r.GET("/links", func(c *forest.Ctx) error {
			links, err := linkRepo.Query().OrderBy("id", orm.Desc).Limit(100).All(c.Context())
			if err != nil {
				return err
			}
			return c.OK(map[string]any{
				"items": links,
				"count": len(links),
				"cache": cacheStore.Stats(),
			})
		}).Summary("List short links and cache telemetry").Tags("Links")

		r.GET("/links/:code", func(c *forest.Ctx) error {
			code := c.Param("code")
			link, err := linkRepo.Query().WhereEq("code", code).First(c.Context())
			if err != nil {
				if errors.Is(err, orm.ErrNotFound) {
					return forest.NotFound("short link %q not found", code)
				}
				return err
			}
			return c.OK(link)
		}).Summary("Inspect short link analytics").Tags("Links")
	})

	// Hot redirect route mounted at root /:code using cache.Remember + async queue click tracking
	redirectCtrl := forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/:code", func(c *forest.Ctx) error {
			code := c.Param("code")
			cacheKey := "link:" + code

			target, err := cache.Remember(c.Context(), cacheStore, cacheKey, cfg.CacheTTL, func(lCtx context.Context) (cachedTarget, error) {
				link, err := linkRepo.Query().WhereEq("code", code).First(lCtx)
				if err != nil {
					if errors.Is(err, orm.ErrNotFound) {
						return cachedTarget{}, forest.NotFound("short link %q not found", code)
					}
					return cachedTarget{}, err
				}
				return cachedTarget{LinkID: link.ID, TargetURL: link.TargetURL}, nil
			})
			if err != nil {
				return err
			}

			payload, _ := json.Marshal(clickEvent{LinkID: target.LinkID, Code: code})
			_ = memQueue.Enqueue(c.Context(), &queue.Job{
				Type:    "clicks.increment",
				Payload: payload,
			})

			return c.Redirect(http.StatusFound, target.TargetURL)
		}).Summary("Redirect short code to target URL").Tags("Redirect").Response(302, "Found redirect")
	})

	reg := metrics.NewMetrics()
	traceStore := trace.NewMemoryStore(500)
	obs := observe.NewCollector(traceStore)
	trace.SetRecorder(obs)
	setGlobalFalse := false

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		cache.Module(cacheStore),
		queue.Module(memQueue),
		trace.Module(trace.ModuleOptions{Store: traceStore, MountAPI: true, SetGlobal: false}),
		metrics.Module(reg),
		observe.Module(observe.ModuleOptions{Collector: obs, SetGlobal: &setGlobalFalse}),
		forest.NewModule("links").
			OnDestroy(func(_ context.Context, _ *forest.Container) error {
				stopWorker()
				return nil
			}).
			Controllers(apiCtrl),
		forest.NewModule("redirect").
			SkipGlobalPrefix().
			Controllers(redirectCtrl),
	},
		forest.WithName("TwigLink"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "TwigLink URL Shortener API",
			Version:     "1.0.0",
			Description: "High-throughput URL shortener with cache.Remember, multi-tier throttling, and async click analytics",
		}),
		forest.WithHealthChecks(
			observe.ORMHealthCheck("sqlite", engine),
			forest.MemoryHealthCheck(512<<20),
		),
	)

	app.Use(
		forest.Recover(app.Logger()),
		forest.RequestID(),
		forest.Helmet(),
	)
	app.UseInterceptors(
		trace.Interceptor(),
		metrics.Interceptor(reg),
	)

	if err := app.Init(ctx); err != nil {
		stopWorker()
		_ = sqlDB.Close()
		return nil, err
	}

	return &TwigLinkApp{
		App:        app,
		Engine:     engine,
		SQLDB:      sqlDB,
		Links:      linkRepo,
		Cache:      cacheStore,
		Queue:      memQueue,
		stopWorker: stopWorker,
	}, nil
}

// Close stops background workers, shuts down the Forest app, and closes SQLite.
func (t *TwigLinkApp) Close(ctx context.Context) error {
	t.stopWorker()
	_ = t.App.Close(ctx)
	return t.SQLDB.Close()
}
