package main

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/mail"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/orm"
	"github.com/nuulabhq/goforest/trace"
)

/* ───────────────────────── Domain Entities ───────────────────────── */

type IdentityUser struct {
	orm.Model
	Email        string `orm:"unique,notNull,index" json:"email"`
	PasswordHash string `orm:"notNull" json:"-" serialize:"-"`
	Provider     string `orm:"notNull,default:'local'" json:"provider"`
	ProviderID   string `orm:"index" json:"provider_id"`
	Name         string `orm:"notNull" json:"name"`
}

func (IdentityUser) TableName() string { return "identity_users" }

func (u IdentityUser) ToPrincipal() *auth.Principal {
	return &auth.Principal{
		Subject: u.Email,
		Roles:   []string{"user"},
		Meta: map[string]any{
			"user_id":  u.ID,
			"provider": u.Provider,
		},
	}
}

var (
	ColIdentityEmail = orm.Column[string]("email")
)

/* ───────────────────────── App Config & DTOs ───────────────────────── */

type GroveAuthConfig struct {
	SQLiteDSN          string
	JWTSecret          string
	URLSecret          string
	CSRFSecret         string
	OAuthStateSecret   string
	GitHubClientID     string
	GitHubClientSecret string
	GitHubRedirectURL  string
	// Optional overrides for testing against a mock OAuth2 server
	GitHubAuthURL     string
	GitHubTokenURL    string
	GitHubUserInfoURL string
	HTTPClient        *http.Client
}

type RegisterReq struct {
	Email    string `json:"email" validate:"required,email"`
	Password string `json:"password" validate:"required,min=8"`
	Name     string `json:"name" validate:"required,min=2"`
}

type RefreshReq struct {
	RefreshToken string `json:"refresh_token" validate:"required"`
}

type ForgotPasswordReq struct {
	Email string `json:"email" validate:"required,email"`
}

type ResetPasswordReq struct {
	NewPassword string `json:"new_password" validate:"required,min=8"`
}

type BrowserSettingsReq struct {
	Theme string `json:"theme" validate:"required"`
}

/* ───────────────────────── GroveAuth Application ───────────────────────── */

type GroveAuthApp struct {
	App        *forest.App
	Engine     *orm.Engine
	SQLDB      *sql.DB
	Users      *orm.Repository[IdentityUser]
	JWT        *auth.JWT
	RefreshMgr *auth.RefreshTokenManager
	FakeMail   *mail.FakeDriver
	URLSecret  string
}

func NewGroveAuthApp(ctx context.Context, cfg GroveAuthConfig) (*GroveAuthApp, error) {
	if cfg.SQLiteDSN == "" {
		cfg.SQLiteDSN = fmt.Sprintf("file:groveauth_%d?mode=memory&cache=shared", time.Now().UnixNano())
	}
	if cfg.JWTSecret == "" {
		cfg.JWTSecret = "groveauth-jwt-secret-32-bytes-ok!"
	}
	if cfg.URLSecret == "" {
		cfg.URLSecret = "groveauth-signed-url-secret-key!!"
	}
	if cfg.CSRFSecret == "" {
		cfg.CSRFSecret = "groveauth-csrf-secret-key-32bytes"
	}
	if cfg.OAuthStateSecret == "" {
		cfg.OAuthStateSecret = "groveauth-oauth-state-secret-key!"
	}
	if cfg.GitHubClientID == "" {
		cfg.GitHubClientID = "gh_client_demo"
	}
	if cfg.GitHubClientSecret == "" {
		cfg.GitHubClientSecret = "gh_secret_demo"
	}
	if cfg.GitHubRedirectURL == "" {
		cfg.GitHubRedirectURL = "http://127.0.0.1/api/v1/auth/oauth/github/callback"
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
	if err := engine.AutoMigrate(ctx, IdentityUser{}); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("auto-migrate: %w", err)
	}
	if rep, err := engine.VerifyModels(ctx, IdentityUser{}); err != nil || rep.Err() != nil {
		_ = sqlDB.Close()
		if err != nil {
			return nil, err
		}
		return nil, rep.Err()
	}

	userRepo := orm.NewRepository[IdentityUser](engine)
	jwtSvc, err := auth.NewJWT(auth.JWTConfig{
		Secret: cfg.JWTSecret,
		Issuer: "groveauth",
		TTL:    time.Hour,
	})
	if err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	refreshMgr := auth.NewRefreshTokenManager(nil, 30*24*time.Hour)
	fakeMail := mail.NewFakeDriver()
	mailer := mail.New(fakeMail, "identity@groveauth.dev")

	issueTokens := func(cCtx context.Context, u IdentityUser) (string, string, error) {
		access, err := jwtSvc.Sign(auth.Claims{
			Subject: u.Email,
			Roles:   []string{"user"},
			Meta:    map[string]any{"uid": u.ID, "provider": u.Provider},
		})
		if err != nil {
			return "", "", err
		}
		refresh, _, err := refreshMgr.Issue(cCtx, u.Email, map[string]any{"provider": u.Provider})
		if err != nil {
			return "", "", err
		}
		return access, refresh, nil
	}

	// Passport Strategies: Local, JWT, and GitHub OAuth2 (PKCE S256)
	localStrat := auth.NewLocalStrategy(auth.LocalStrategyConfig{
		Validate: func(c *forest.Ctx, username, password string) (any, error) {
			u, err := userRepo.Query().Filter(ColIdentityEmail.Eq(strings.ToLower(username))).First(c.Context())
			if err != nil || !auth.VerifyPassword(password, u.PasswordHash) {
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
		),
		Validate: func(c *forest.Ctx, claims *auth.Claims) (any, error) {
			u, err := userRepo.Query().Filter(ColIdentityEmail.Eq(claims.Subject)).First(c.Context())
			if err != nil {
				return nil, fmt.Errorf("user not found")
			}
			return *u, nil
		},
	})

	ghCfg := auth.GitHubOAuth2Config(
		cfg.GitHubClientID,
		cfg.GitHubClientSecret,
		cfg.GitHubRedirectURL,
		cfg.OAuthStateSecret,
		func(c *forest.Ctx, profile *auth.OAuth2Profile) (any, error) {
			email := strings.ToLower(strings.TrimSpace(profile.Email))
			if email == "" {
				email = fmt.Sprintf("%s@github.local", profile.ID)
			}
			u, err := userRepo.Query().Filter(ColIdentityEmail.Eq(email)).First(c.Context())
			if err == nil && u != nil {
				u.Provider = "github"
				u.ProviderID = profile.ID
				if profile.Name != "" {
					u.Name = profile.Name
				}
				_ = userRepo.Update(c.Context(), u)
				return *u, nil
			}
			created := IdentityUser{
				Email:        email,
				PasswordHash: "oauth2-only",
				Provider:     "github",
				ProviderID:   profile.ID,
				Name:         profile.Name,
			}
			if err := userRepo.Create(c.Context(), &created); err != nil {
				return nil, err
			}
			return created, nil
		},
	)
	if cfg.GitHubAuthURL != "" {
		ghCfg.AuthURL = cfg.GitHubAuthURL
	}
	if cfg.GitHubTokenURL != "" {
		ghCfg.TokenURL = cfg.GitHubTokenURL
	}
	if cfg.GitHubUserInfoURL != "" {
		ghCfg.UserInfoURL = cfg.GitHubUserInfoURL
	}
	if cfg.HTTPClient != nil {
		ghCfg.HTTPClient = cfg.HTTPClient
	}
	githubStrat := auth.NewOAuth2Strategy(ghCfg)

	// Auth API Controller
	authCtrl := forest.ControllerFunc(func(r *forest.Router) {
		auth.MountOAuth2Routes(r, "/auth/oauth", githubStrat, func(c *forest.Ctx) error {
			u, ok := auth.User[IdentityUser](c)
			if !ok {
				return forest.Unauthorized("oauth2 user missing")
			}
			access, refresh, err := issueTokens(c.Context(), u)
			if err != nil {
				return err
			}
			return c.OK(map[string]any{
				"provider":      u.Provider,
				"provider_id":   u.ProviderID,
				"email":         u.Email,
				"name":          u.Name,
				"access_token":  access,
				"refresh_token": refresh,
			})
		})

		r.POST("/auth/register", forest.Handle(func(c *forest.Ctx, req RegisterReq) (map[string]any, error) {
			hash, err := auth.HashPassword(req.Password)
			if err != nil {
				return nil, err
			}
			u := IdentityUser{
				Email:        strings.ToLower(req.Email),
				PasswordHash: hash,
				Provider:     "local",
				Name:         req.Name,
			}
			if err := userRepo.Create(c.Context(), &u); err != nil {
				return nil, forest.Conflict("email already registered")
			}
			access, refresh, err := issueTokens(c.Context(), u)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"user":          u,
				"access_token":  access,
				"refresh_token": refresh,
			}, nil
		})).Summary("Register local user").Tags("Auth")

		r.POST("/auth/login", func(c *forest.Ctx) error {
			u, ok := auth.User[IdentityUser](c)
			if !ok {
				return forest.Unauthorized("invalid credentials")
			}
			access, refresh, err := issueTokens(c.Context(), u)
			if err != nil {
				return err
			}
			return c.OK(map[string]any{
				"email":         u.Email,
				"access_token":  access,
				"refresh_token": refresh,
			})
		}).Guards(auth.AuthGuard("local")).Summary("Login via LocalStrategy").Tags("Auth")

		r.POST("/auth/refresh", forest.Handle(func(c *forest.Ctx, req RefreshReq) (map[string]any, error) {
			newRefresh, rec, err := refreshMgr.Rotate(c.Context(), req.RefreshToken)
			if err != nil {
				return nil, forest.Unauthorized("refresh token invalid or reused: %v", err)
			}
			u, err := userRepo.Query().Filter(ColIdentityEmail.Eq(rec.Subject)).First(c.Context())
			if err != nil {
				return nil, forest.Unauthorized("user not found")
			}
			access, err := jwtSvc.Sign(auth.Claims{
				Subject: u.Email,
				Roles:   []string{"user"},
				Meta:    map[string]any{"uid": u.ID, "provider": u.Provider},
			})
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"access_token":  access,
				"refresh_token": newRefresh,
			}, nil
		})).Summary("Rotate refresh token with automatic reuse detection").Tags("Auth")

		r.POST("/auth/logout-all", func(c *forest.Ctx) error {
			u, ok := auth.User[IdentityUser](c)
			if !ok {
				return forest.Unauthorized("unauthenticated")
			}
			if err := refreshMgr.RevokeAll(c.Context(), u.Email); err != nil {
				return err
			}
			return c.OK(map[string]any{
				"revoked_all": true,
				"email":       u.Email,
			})
		}).Guards(auth.AuthGuard("jwt")).Summary("Logout all devices via RefreshTokenManager.RevokeAll").Tags("Auth")

		r.GET("/auth/me", func(c *forest.Ctx) error {
			u, ok := auth.User[IdentityUser](c)
			if !ok {
				return forest.Unauthorized("unauthenticated")
			}
			return c.OK(map[string]any{
				"id":          u.ID,
				"email":       u.Email,
				"name":        u.Name,
				"provider":    u.Provider,
				"provider_id": u.ProviderID,
			})
		}).Guards(auth.AuthGuard("jwt")).Summary("Get authenticated identity profile").Tags("Auth")

		r.POST("/auth/forgot-password", forest.Handle(func(c *forest.Ctx, req ForgotPasswordReq) (map[string]any, error) {
			email := strings.ToLower(req.Email)
			u, err := userRepo.Query().Filter(ColIdentityEmail.Eq(email)).First(c.Context())
			if err != nil {
				return nil, forest.NotFound("account not found")
			}
			signedPath, err := forest.TemporarySignedURL(
				fmt.Sprintf("/api/v1/auth/reset-password?email=%s", u.Email),
				cfg.URLSecret,
				15*time.Minute,
			)
			if err != nil {
				return nil, err
			}
			if err := mailer.Send(c.Context(), mail.Message{
				To:      []string{u.Email},
				Subject: "Reset your GroveAuth password",
				Text:    "Reset link: " + signedPath,
			}); err != nil {
				return nil, err
			}
			return map[string]any{
				"sent":      true,
				"reset_url": signedPath,
			}, nil
		})).Summary("Send signed password reset URL via mail").Tags("Auth")

		r.POST("/auth/reset-password", forest.Handle(func(c *forest.Ctx, req ResetPasswordReq) (map[string]any, error) {
			email := strings.ToLower(c.Query("email"))
			u, err := userRepo.Query().Filter(ColIdentityEmail.Eq(email)).First(c.Context())
			if err != nil {
				return nil, forest.NotFound("user not found")
			}
			hash, err := auth.HashPassword(req.NewPassword)
			if err != nil {
				return nil, err
			}
			u.PasswordHash = hash
			if err := userRepo.Update(c.Context(), u); err != nil {
				return nil, err
			}
			return map[string]any{
				"reset": true,
				"email": u.Email,
			}, nil
		})).Guards(forest.SignedURLGuard(cfg.URLSecret)).Summary("Complete password reset via SignedURLGuard").Tags("Auth")
	})

	// Browser Module protected by HMAC Double-Submit Cookie CSRF middleware
	browserCtrl := forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/csrf", func(c *forest.Ctx) error {
			return c.OK(map[string]any{
				"csrf_token": forest.CSRFToken(c),
			})
		}).Summary("Issue CSRF cookie and return active CSRF token").Tags("Browser")

		r.POST("/settings", forest.Handle(func(c *forest.Ctx, req BrowserSettingsReq) (map[string]any, error) {
			return map[string]any{
				"saved": true,
				"theme": req.Theme,
			}, nil
		})).Summary("Update browser settings (CSRF-protected)").Tags("Browser")
	})

	browserMod := forest.NewModule("browser").
		SkipGlobalPrefix().
		Prefix("/browser").
		Middleware(forest.CSRF(forest.CSRFConfig{
			Secret: cfg.CSRFSecret,
		})).
		Controllers(browserCtrl)

	traceStore := trace.NewMemoryStore(500)
	obs := observe.NewCollector(traceStore)
	trace.SetRecorder(obs)
	setGlobalFalse := false

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		mail.Module(mailer),
		auth.PassportModule(localStrat, jwtStrat, githubStrat),
		trace.Module(trace.ModuleOptions{Store: traceStore, MountAPI: true, SetGlobal: false}),
		observe.Module(observe.ModuleOptions{Collector: obs, SetGlobal: &setGlobalFalse}),
		forest.NewModule("auth").Controllers(authCtrl),
		browserMod,
	},
		forest.WithName("GroveAuth"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api/v1"),
		forest.WithOpenAPI(forest.OpenAPIConfig{Title: "GroveAuth Social OAuth2 & Identity Hub API"}),
		forest.WithHealthChecks(observe.ORMHealthCheck("sqlite", engine)),
	)

	app.Use(forest.Recover(app.Logger()), forest.RequestID(), forest.Helmet())
	app.UseInterceptors(trace.Interceptor())

	if err := app.Init(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	return &GroveAuthApp{
		App:        app,
		Engine:     engine,
		SQLDB:      sqlDB,
		Users:      userRepo,
		JWT:        jwtSvc,
		RefreshMgr: refreshMgr,
		FakeMail:   fakeMail,
		URLSecret:  cfg.URLSecret,
	}, nil
}

func (ga *GroveAuthApp) Close(ctx context.Context) error {
	_ = ga.App.Close(ctx)
	return ga.SQLDB.Close()
}
