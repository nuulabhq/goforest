package auth_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
)

type domainUser struct {
	ID    string   `json:"id"`
	Email string   `json:"email"`
	Roles []string `json:"roles"`
}

func (u domainUser) ToPrincipal() *auth.Principal {
	return &auth.Principal{Subject: u.ID, Roles: u.Roles}
}

func TestPassportLocalJWTAPIKeySessionAndMultiStrategyFallback(t *testing.T) {
	jwtSvc, err := auth.NewJWT(auth.JWTConfig{Secret: "passport-test-secret", Issuer: "forest", TTL: time.Hour})
	if err != nil {
		t.Fatalf("NewJWT: %v", err)
	}
	sessions, err := auth.NewSessionManager(auth.SessionConfig{
		CookieName: "forest_sid",
		Secret:     "session-secret-32-bytes-minimum!",
		TTL:        time.Hour,
	})
	if err != nil {
		t.Fatalf("NewSessionManager: %v", err)
	}

	localStrat := auth.NewLocalStrategy(auth.LocalStrategyConfig{
		Validate: func(_ *forest.Ctx, username, password string) (any, error) {
			if (username == "lumberjack" || username == "jack@forest.dev") && password == "timber123" {
				return domainUser{ID: "u_1", Email: "jack@forest.dev", Roles: []string{"admin"}}, nil
			}
			return nil, errors.New("bad username or password")
		},
	})

	jwtStrat := auth.NewJWTStrategy(auth.JWTStrategyConfig{
		Verifier: jwtSvc,
		Extractor: auth.ChainExtractors(
			auth.FromBearer(),
			auth.FromCookie("access_token"),
			auth.FromQuery("token"),
		),
		Validate: func(_ *forest.Ctx, c *auth.Claims) (any, error) {
			if c.Subject == "revoked" {
				return nil, errors.New("user revoked")
			}
			return domainUser{ID: c.Subject, Email: c.Subject + "@forest.dev", Roles: c.Roles}, nil
		},
	})

	apiKeyStrat := auth.NewAPIKeyStrategy(auth.APIKeyStrategyConfig{
		Validate: func(_ *forest.Ctx, key string) (any, error) {
			if key == "fk_live_123" {
				return domainUser{ID: "svc_bot", Email: "bot@forest.dev", Roles: []string{"service"}}, nil
			}
			return nil, errors.New("invalid api key")
		},
	})

	sessStrat := auth.NewSessionStrategy(sessions, func(_ *forest.Ctx, p *auth.Principal) (any, error) {
		return domainUser{ID: p.Subject, Email: "sess@forest.dev", Roles: p.Roles}, nil
	})

	ctrl := forest.ControllerFunc(func(r *forest.Router) {
		r.POST("/login", func(c *forest.Ctx) error {
			u, _ := auth.User[domainUser](c)
			tok, err := jwtSvc.Sign(auth.Claims{Subject: u.ID, Roles: u.Roles})
			if err != nil {
				return err
			}
			return c.OK(map[string]any{"user": u, "access_token": tok, "strategy": auth.AuthStrategyName(c)})
		}).Guards(auth.AuthGuard("local"))

		// Multi-strategy fallback: JWT OR API key
		r.GET("/data", func(c *forest.Ctx) error {
			u, _ := auth.User[domainUser](c)
			return c.OK(map[string]any{"id": u.ID, "via": auth.AuthStrategyName(c)})
		}).Guards(auth.AuthGuard("jwt", "api-key"))

		// Passport user auto-syncs Principal -> RolesGuard works seamlessly!
		r.GET("/admin", func(c *forest.Ctx) error {
			u, _ := auth.User[domainUser](c)
			return c.OK(map[string]string{"admin": u.ID})
		}).Guards(auth.AuthGuard("jwt"), auth.RolesGuard("admin"))

		// Optional auth
		r.GET("/public", func(c *forest.Ctx) error {
			if u, ok := auth.User[domainUser](c); ok {
				return c.OK(map[string]string{"who": u.ID})
			}
			return c.OK(map[string]string{"who": "guest"})
		}).Guards(auth.OptionalAuthGuard("jwt"))

		// Session strategy routes
		r.POST("/sess-login", func(c *forest.Ctx) error {
			if err := sessions.Set(c, auth.Principal{Subject: "u_sess", Roles: []string{"member"}}); err != nil {
				return err
			}
			return c.OK(map[string]bool{"ok": true})
		})
		r.GET("/sess-me", func(c *forest.Ctx) error {
			u, _ := auth.User[domainUser](c)
			return c.OK(map[string]string{"id": u.ID, "via": auth.AuthStrategyName(c)})
		}).Guards(auth.AuthGuard("session"))
	})

	app := forest.New([]*forest.Module{
		auth.PassportModule(localStrat, jwtStrat, apiKeyStrat, sessStrat),
		forest.NewModule("api").Controllers(ctrl),
	})
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// 1. LocalStrategy login via JSON email fallback
	loginReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(`{"email":"jack@forest.dev","password":"timber123"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	app.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != 200 {
		t.Fatalf("local login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var loginRes struct {
		AccessToken string `json:"access_token"`
		Strategy    string `json:"strategy"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginRes)
	if loginRes.AccessToken == "" || loginRes.Strategy != "local" {
		t.Fatalf("unexpected login response: %+v", loginRes)
	}

	// LocalStrategy rejects bad password
	badLogin := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(`{"username":"lumberjack","password":"wrong"}`))
	badLogin.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	app.ServeHTTP(badRec, badLogin)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on bad local login, got %d", badRec.Code)
	}

	// 2. Multi-strategy /data with JWT via cookie extractor
	jwtCookieReq := httptest.NewRequest(http.MethodGet, "/data", nil)
	jwtCookieReq.AddCookie(&http.Cookie{Name: "access_token", Value: loginRes.AccessToken})
	jwtCookieRec := httptest.NewRecorder()
	app.ServeHTTP(jwtCookieRec, jwtCookieReq)
	if jwtCookieRec.Code != 200 || !strings.Contains(jwtCookieRec.Body.String(), `"via":"jwt"`) {
		t.Fatalf("JWT cookie auth failed: %d %s", jwtCookieRec.Code, jwtCookieRec.Body.String())
	}

	// 3. Multi-strategy /data falls back to API key
	apiReq := httptest.NewRequest(http.MethodGet, "/data", nil)
	apiReq.Header.Set("X-API-Key", "fk_live_123")
	apiRec := httptest.NewRecorder()
	app.ServeHTTP(apiRec, apiReq)
	if apiRec.Code != 200 || !strings.Contains(apiRec.Body.String(), `"via":"api-key"`) {
		t.Fatalf("API key fallback failed: %d %s", apiRec.Code, apiRec.Body.String())
	}

	// 4. Revoked subject rejected by JWTStrategy Validate hook
	revokedTok, _ := jwtSvc.Sign(auth.Claims{Subject: "revoked"})
	revReq := httptest.NewRequest(http.MethodGet, "/data?token="+revokedTok, nil)
	revRec := httptest.NewRecorder()
	app.ServeHTTP(revRec, revReq)
	if revRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for revoked JWT user, got %d", revRec.Code)
	}

	// 5. PrincipalProvider auto-sync with RolesGuard on /admin
	admReq := httptest.NewRequest(http.MethodGet, "/admin", nil)
	admReq.Header.Set("Authorization", "Bearer "+loginRes.AccessToken)
	admRec := httptest.NewRecorder()
	app.ServeHTTP(admRec, admReq)
	if admRec.Code != 200 {
		t.Fatalf("expected admin route 200, got %d %s", admRec.Code, admRec.Body.String())
	}

	// 6. OptionalAuthGuard lets guest through
	pubRec := httptest.NewRecorder()
	app.ServeHTTP(pubRec, httptest.NewRequest(http.MethodGet, "/public", nil))
	if pubRec.Code != 200 || !strings.Contains(pubRec.Body.String(), `"who":"guest"`) {
		t.Fatalf("OptionalAuthGuard guest failed: %d %s", pubRec.Code, pubRec.Body.String())
	}

	// 7. SessionStrategy login + /sess-me
	sLoginRec := httptest.NewRecorder()
	app.ServeHTTP(sLoginRec, httptest.NewRequest(http.MethodPost, "/sess-login", nil))
	sMeReq := httptest.NewRequest(http.MethodGet, "/sess-me", nil)
	for _, ck := range sLoginRec.Result().Cookies() {
		sMeReq.AddCookie(ck)
	}
	sMeRec := httptest.NewRecorder()
	app.ServeHTTP(sMeRec, sMeReq)
	if sMeRec.Code != 200 || !strings.Contains(sMeRec.Body.String(), `"id":"u_sess"`) {
		t.Fatalf("SessionStrategy failed: %d %s", sMeRec.Code, sMeRec.Body.String())
	}
}

func TestPassportOAuth2PKCEAndSocialCallback(t *testing.T) {
	var expectedChallenge string

	// Mock OAuth2 Authorization + Token + UserInfo server verifying PKCE S256
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			_ = r.ParseForm()
			if r.FormValue("code") != "auth_code_xyz" {
				http.Error(w, "bad code", 400)
				return
			}
			verifier := r.FormValue("code_verifier")
			sum := sha256.Sum256([]byte(verifier))
			gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
			if gotChallenge != expectedChallenge {
				http.Error(w, "pkce mismatch", 400)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "gho_test_token",
				"refresh_token": "ghr_test_refresh",
				"token_type":    "bearer",
				"expires_in":    3600,
			})
		case "/userinfo":
			if r.Header.Get("Authorization") != "Bearer gho_test_token" {
				http.Error(w, "unauthorized", 401)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":         12345,
				"login":      "lumberjack",
				"email":      "jack@forest.dev",
				"avatar_url": "https://forest.dev/gopher.png",
			})
		}
	}))
	defer provider.Close()

	cfg := auth.GitHubOAuth2Config("cid", "csec", "http://app.local/auth/github/callback", "oauth-state-secret",
		func(_ *forest.Ctx, p *auth.OAuth2Profile) (any, error) {
			return domainUser{ID: p.Provider + ":" + p.ID, Email: p.Email, Roles: []string{"user"}}, nil
		},
	)
	cfg.AuthURL = provider.URL + "/authorize"
	cfg.TokenURL = provider.URL + "/token"
	cfg.UserInfoURL = provider.URL + "/userinfo"
	ghStrat := auth.NewOAuth2Strategy(cfg)

	ctrl := forest.ControllerFunc(func(r *forest.Router) {
		auth.MountOAuth2Routes(r, "/auth", ghStrat, func(c *forest.Ctx) error {
			u, _ := auth.User[domainUser](c)
			return c.OK(map[string]any{"user": u, "strategy": auth.AuthStrategyName(c)})
		})
	})
	app := forest.New([]*forest.Module{
		auth.PassportModule(ghStrat),
		forest.NewModule("oauth").Controllers(ctrl),
	})
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// 1. BeginAuth redirects to provider with PKCE challenge & sets signed state cookie
	startRec := httptest.NewRecorder()
	app.ServeHTTP(startRec, httptest.NewRequest(http.MethodGet, "/auth/github", nil))
	if startRec.Code != http.StatusFound {
		t.Fatalf("expected 302 redirect, got %d", startRec.Code)
	}
	loc, err := url.Parse(startRec.Header().Get("Location"))
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}
	state := loc.Query().Get("state")
	expectedChallenge = loc.Query().Get("code_challenge")
	if state == "" || expectedChallenge == "" || loc.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("missing PKCE/state params in redirect: %s", loc.String())
	}
	stateCookies := startRec.Result().Cookies()
	if len(stateCookies) == 0 {
		t.Fatalf("expected signed state cookie")
	}

	// 2. CSRF state mismatch rejected with 401
	badCb := httptest.NewRequest(http.MethodGet, "/auth/github/callback?code=auth_code_xyz&state=wrong_state", nil)
	badCb.AddCookie(stateCookies[0])
	badRec := httptest.NewRecorder()
	app.ServeHTTP(badRec, badCb)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on state mismatch, got %d", badRec.Code)
	}

	// 3. Valid callback exchanges code with PKCE verifier and hydrates domainUser
	okCb := httptest.NewRequest(http.MethodGet, "/auth/github/callback?code=auth_code_xyz&state="+url.QueryEscape(state), nil)
	okCb.AddCookie(stateCookies[0])
	okRec := httptest.NewRecorder()
	app.ServeHTTP(okRec, okCb)
	if okRec.Code != 200 || !strings.Contains(okRec.Body.String(), `"id":"github:12345"`) || !strings.Contains(okRec.Body.String(), `"strategy":"github"`) {
		t.Fatalf("OAuth2 callback failed: %d %s", okRec.Code, okRec.Body.String())
	}
}

func TestRefreshTokenRotationReuseDetectionAndRevocation(t *testing.T) {
	mgr := auth.NewRefreshTokenManager(nil, time.Hour)

	tok1, rec1, err := mgr.Issue(t.Context(), "user_1", map[string]any{"device": "mac"})
	if err != nil || !strings.HasPrefix(tok1, "frt_") || rec1.FamilyID == "" {
		t.Fatalf("Issue failed: tok=%q rec=%+v err=%v", tok1, rec1, err)
	}

	// Rotate tok1 -> tok2 (same family)
	tok2, rec2, err := mgr.Rotate(t.Context(), tok1)
	if err != nil || tok2 == tok1 || rec2.FamilyID != rec1.FamilyID {
		t.Fatalf("Rotate failed: tok2=%q rec2=%+v err=%v", tok2, rec2, err)
	}

	// Replay of already-used tok1 triggers reuse detection AND revokes entire family (including tok2)!
	if _, _, err := mgr.Rotate(t.Context(), tok1); !errors.Is(err, auth.ErrRefreshTokenReused) {
		t.Fatalf("expected ErrRefreshTokenReused on replay, got %v", err)
	}
	if _, _, err := mgr.Rotate(t.Context(), tok2); !errors.Is(err, auth.ErrRefreshTokenInvalid) {
		t.Fatalf("expected tok2 to be revoked after family compromise, got %v", err)
	}

	// Issue two families for user_2 -> RevokeAll revokes both
	a1, _, _ := mgr.Issue(t.Context(), "user_2", nil)
	a2, _, _ := mgr.Issue(t.Context(), "user_2", nil)
	if err := mgr.RevokeAll(t.Context(), "user_2"); err != nil {
		t.Fatalf("RevokeAll: %v", err)
	}
	if _, _, err := mgr.Rotate(t.Context(), a1); !errors.Is(err, auth.ErrRefreshTokenInvalid) {
		t.Fatalf("expected a1 revoked, got %v", err)
	}
	if _, _, err := mgr.Rotate(t.Context(), a2); !errors.Is(err, auth.ErrRefreshTokenInvalid) {
		t.Fatalf("expected a2 revoked, got %v", err)
	}
}
