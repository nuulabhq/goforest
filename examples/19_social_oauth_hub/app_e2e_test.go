package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/e2e"
)

func TestGroveAuthOAuth2PKCECSRFResetAndRefreshRevokeAllE2E(t *testing.T) {
	// 1. Stand up a real mock GitHub OAuth2 server that strictly validates PKCE S256!
	var (
		mu              sync.Mutex
		savedChallenge  string
		savedAuthCode   = "gh_auth_code_pkce_999"
		expectedAccess  = "gho_mock_access_token_xyz"
		pkceVerified    bool
	)

	mockGitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/authorize":
			q := r.URL.Query()
			if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
				http.Error(w, "missing PKCE S256 challenge", http.StatusBadRequest)
				return
			}
			mu.Lock()
			savedChallenge = q.Get("code_challenge")
			mu.Unlock()
			cb, _ := url.Parse(q.Get("redirect_uri"))
			cq := cb.Query()
			cq.Set("code", savedAuthCode)
			cq.Set("state", q.Get("state"))
			cb.RawQuery = cq.Encode()
			http.Redirect(w, r, cb.String(), http.StatusFound)

		case "/login/oauth/access_token":
			_ = r.ParseForm()
			if r.FormValue("code") != savedAuthCode {
				http.Error(w, "invalid code", http.StatusBadRequest)
				return
			}
			verifier := r.FormValue("code_verifier")
			sum := sha256.Sum256([]byte(verifier))
			gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
			mu.Lock()
			want := savedChallenge
			if gotChallenge == want && want != "" {
				pkceVerified = true
			}
			mu.Unlock()
			if gotChallenge != want || want == "" {
				http.Error(w, "PKCE S256 verifier mismatch", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": expectedAccess,
				"token_type":   "bearer",
				"expires_in":   3600,
			})

		case "/user":
			if r.Header.Get("Authorization") != "Bearer "+expectedAccess {
				http.Error(w, "invalid bearer token", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":    424242,
				"login": "octoforest",
				"name":  "Octo Forest",
				"email": "octo@groveauth.dev",
			})

		default:
			http.NotFound(w, r)
		}
	}))
	defer mockGitHub.Close()

	ga, err := NewGroveAuthApp(t.Context(), GroveAuthConfig{
		SQLiteDSN:          fmt.Sprintf("file:ga_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		GitHubClientID:     "gh_test_client",
		GitHubClientSecret: "gh_test_secret",
		GitHubAuthURL:      mockGitHub.URL + "/login/oauth/authorize",
		GitHubTokenURL:     mockGitHub.URL + "/login/oauth/access_token",
		GitHubUserInfoURL:  mockGitHub.URL + "/user",
		HTTPClient:         mockGitHub.Client(),
	})
	if err != nil {
		t.Fatalf("NewGroveAuthApp: %v", err)
	}
	defer ga.Close(t.Context())

	suite := e2e.Start(t, ga.App)

	// 2. Complete full OAuth2 PKCE S256 login flow:
	//    GET /api/v1/auth/oauth/github -> 302 + signed state cookie -> mock GitHub -> callback -> SQLite user
	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	beginResp, err := noRedirectClient.Get(suite.BaseURL() + "/api/v1/auth/oauth/github")
	if err != nil {
		t.Fatalf("begin oauth2: %v", err)
	}
	_ = beginResp.Body.Close()
	if beginResp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 redirect on OAuth2 begin, got %d", beginResp.StatusCode)
	}
	var stateCookie *http.Cookie
	for _, ck := range beginResp.Cookies() {
		if ck.Name == "forest_oauth2_github" {
			stateCookie = ck
		}
	}
	if stateCookie == nil {
		t.Fatalf("expected signed forest_oauth2_github state cookie, got %+v", beginResp.Cookies())
	}

	// Send browser redirect to mock GitHub /authorize
	authLoc := beginResp.Header.Get("Location")
	ghResp, err := noRedirectClient.Get(authLoc)
	if err != nil {
		t.Fatalf("mock GitHub authorize: %v", err)
	}
	_ = ghResp.Body.Close()
	if ghResp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 from mock GitHub authorize, got %d", ghResp.StatusCode)
	}

	// Extract code & state from callback URL and hit our live Forest server callback with signed state cookie
	cbParsed, err := url.Parse(ghResp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("parse callback URL: %v", err)
	}
	cbPath := "/api/v1/auth/oauth/github/callback?" + cbParsed.RawQuery
	cbRes := suite.Get(cbPath).Cookie(stateCookie).Do().ExpectOK()
	cbRes.ExpectJSONPath("$.provider", "github").
		ExpectJSONPath("$.provider_id", "424242").
		ExpectJSONPath("$.email", "octo@groveauth.dev").
		ExpectJSONPath("$.name", "Octo Forest")

	mu.Lock()
	verified := pkceVerified
	mu.Unlock()
	if !verified {
		t.Fatalf("mock GitHub did not verify PKCE S256 verifier!")
	}

	var oauthOut map[string]any
	cbRes.DecodeJSON(&oauthOut)
	oauthAccess, _ := oauthOut["access_token"].(string)

	// Verify OAuth2-created user exists in SQLite & works with JWTStrategy
	suite.AsBearer(oauthAccess).Get("/api/v1/auth/me").Do().
		ExpectOK().
		ExpectJSONPath("$.email", "octo@groveauth.dev").
		ExpectJSONPath("$.provider", "github")

	// 3. Test forest.CSRF protection on browser endpoints:
	//    POST without CSRF cookie/header -> 403 Forbidden
	suite.Post("/browser/settings").JSON(map[string]any{"theme": "dark"}).Do().ExpectStatus(http.StatusForbidden)

	//    GET /browser/csrf issues cookie + token -> POST with both succeeds!
	csrfRes := suite.Get("/browser/csrf").Do().ExpectOK()
	var csrfOut map[string]any
	csrfRes.DecodeJSON(&csrfOut)
	csrfToken, _ := csrfOut["csrf_token"].(string)
	if csrfToken == "" {
		t.Fatalf("expected non-empty csrf_token")
	}
	var csrfCookie *http.Cookie
	for _, ck := range csrfRes.Raw.Cookies() {
		if ck.Name == "forest_csrf" {
			csrfCookie = ck
		}
	}
	if csrfCookie == nil {
		t.Fatalf("expected forest_csrf cookie from GET /browser/csrf")
	}
	// Missing header with cookie still rejected
	suite.Post("/browser/settings").Cookie(csrfCookie).JSON(map[string]any{"theme": "dark"}).Do().ExpectStatus(http.StatusForbidden)
	// Valid cookie + X-CSRF-Token passes!
	suite.Post("/browser/settings").
		Cookie(csrfCookie).
		Header("X-CSRF-Token", csrfToken).
		JSON(map[string]any{"theme": "forest-dark"}).
		Do().ExpectCreated().ExpectJSONPath("$.saved", true).ExpectJSONPath("$.theme", "forest-dark")

	// 4. Test local registration + Password Reset Signed URL flow (mail.FakeDriver + SignedURLGuard)
	regRes := suite.Post("/api/v1/auth/register").JSON(map[string]any{
		"email":    "alice@groveauth.dev",
		"password": "OldPassword!123",
		"name":     "Alice Grove",
	}).Do().ExpectCreated()
	if strings.Contains(string(regRes.Body), "password_hash") {
		t.Fatalf("password_hash leaked in response!")
	}

	forgotRes := suite.Post("/api/v1/auth/forgot-password").JSON(map[string]any{
		"email": "alice@groveauth.dev",
	}).Do().ExpectCreated().ExpectJSONPath("$.sent", true)

	if !ga.FakeMail.HasSentTo("alice@groveauth.dev", "Reset") {
		t.Fatalf("expected password reset email captured by mail.FakeDriver")
	}
	var forgotOut map[string]any
	forgotRes.DecodeJSON(&forgotOut)
	resetURL, _ := forgotOut["reset_url"].(string)

	// Tampered signed URL must be rejected with 403
	suite.Post(resetURL + "tampered").JSON(map[string]any{
		"new_password": "NewPassword!456",
	}).Do().ExpectStatus(http.StatusForbidden)

	// Valid signed URL resets password
	suite.Post(resetURL).JSON(map[string]any{
		"new_password": "NewPassword!456",
	}).Do().ExpectCreated().ExpectJSONPath("$.reset", true)

	// Old password fails LocalStrategy, new password succeeds!
	suite.Post("/api/v1/auth/login").JSON(map[string]any{
		"email":    "alice@groveauth.dev",
		"password": "OldPassword!123",
	}).Do().ExpectStatus(http.StatusUnauthorized)

	dev1Login := suite.Post("/api/v1/auth/login").JSON(map[string]any{
		"email":    "alice@groveauth.dev",
		"password": "NewPassword!456",
	}).Do().ExpectOK()
	var dev1 map[string]any
	dev1Login.DecodeJSON(&dev1)
	aliceAccess, _ := dev1["access_token"].(string)
	dev1Refresh, _ := dev1["refresh_token"].(string)

	// 5. RefreshTokenManager rotation + reuse detection + RevokeAll logout-all-devices
	rotRes := suite.Post("/api/v1/auth/refresh").JSON(map[string]any{
		"refresh_token": dev1Refresh,
	}).Do().ExpectCreated()
	var rotOut map[string]any
	rotRes.DecodeJSON(&rotOut)
	dev1Refresh2, _ := rotOut["refresh_token"].(string)

	// Replaying old rotated token triggers reuse detection (401) and revokes its family!
	suite.Post("/api/v1/auth/refresh").JSON(map[string]any{
		"refresh_token": dev1Refresh,
	}).Do().ExpectStatus(http.StatusUnauthorized)
	suite.Post("/api/v1/auth/refresh").JSON(map[string]any{
		"refresh_token": dev1Refresh2,
	}).Do().ExpectStatus(http.StatusUnauthorized)

	// Issue two fresh device sessions for Alice, then call logout-all (RevokeAll)
	sessA := suite.Post("/api/v1/auth/login").JSON(map[string]any{
		"email":    "alice@groveauth.dev",
		"password": "NewPassword!456",
	}).Do().ExpectOK()
	sessB := suite.Post("/api/v1/auth/login").JSON(map[string]any{
		"email":    "alice@groveauth.dev",
		"password": "NewPassword!456",
	}).Do().ExpectOK()
	var sA, sB map[string]any
	sessA.DecodeJSON(&sA)
	sessB.DecodeJSON(&sB)
	refA, _ := sA["refresh_token"].(string)
	refB, _ := sB["refresh_token"].(string)

	suite.AsBearer(aliceAccess).Post("/api/v1/auth/logout-all").Do().
		ExpectOK().
		ExpectJSONPath("$.revoked_all", true)

	// Both devices' refresh tokens are now revoked!
	suite.Post("/api/v1/auth/refresh").JSON(map[string]any{"refresh_token": refA}).Do().ExpectStatus(http.StatusUnauthorized)
	suite.Post("/api/v1/auth/refresh").JSON(map[string]any{"refresh_token": refB}).Do().ExpectStatus(http.StatusUnauthorized)
}

func BenchmarkGroveAuthJWTProtectedProfile(b *testing.B) {
	ga, err := NewGroveAuthApp(b.Context(), GroveAuthConfig{
		SQLiteDSN: fmt.Sprintf("file:ga_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		b.Fatalf("NewGroveAuthApp: %v", err)
	}
	defer ga.Close(b.Context())

	regW := httptest.NewRecorder()
	regR := httptest.NewRequest(http.MethodPost, "/api/v1/auth/register", strings.NewReader(`{"email":"bench@groveauth.dev","password":"Password!123","name":"Bench User"}`))
	regR.Header.Set("Content-Type", "application/json")
	ga.App.ServeHTTP(regW, regR)
	var out map[string]any
	_ = json.Unmarshal(regW.Body.Bytes(), &out)
	tok, _ := out["access_token"].(string)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		ga.App.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			b.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
	}
}
