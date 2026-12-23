package forest_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
	foresttest "github.com/nuulabhq/goforest/testing"
)

type securityCtrl struct{}

func (c *securityCtrl) Routes(r *forest.Router) {
	r.GET("/csrf-token", func(ctx *forest.Ctx) error {
		return ctx.OK(map[string]string{"csrf": forest.CSRFToken(ctx)})
	})
	r.POST("/submit", func(ctx *forest.Ctx) error {
		return ctx.OK(map[string]bool{"submitted": true})
	})
	r.POST("/webhooks/stripe", func(ctx *forest.Ctx) error {
		return ctx.OK(map[string]bool{"hook": true})
	})
	r.GET("/limited", func(ctx *forest.Ctx) error {
		return ctx.OK(map[string]bool{"ok": true})
	}).Guards(forest.ThrottleGuard(
		forest.ThrottleTier{Name: "burst", Limit: 2, Window: time.Minute},
	))
}

func TestHelmetDynamicCORSCSRFAndMultiTierThrottle(t *testing.T) {
	app := forest.New([]*forest.Module{
		forest.NewModule("sec").Controllers(&securityCtrl{}),
	})
	app.Use(
		forest.Helmet(),
		forest.CORS(forest.CORSConfig{
			AllowOriginFunc:  func(origin string) bool { return strings.HasSuffix(origin, ".forest.dev") },
			AllowCredentials: true,
		}),
		forest.CSRF(forest.CSRFConfig{
			Secret:      "forest-csrf-signing-secret-key",
			ExemptPaths: []string{"/webhooks/"},
		}),
	)

	// 1. Helmet headers + Dynamic CORS subdomain matching
	ta := foresttest.New(t, []*forest.Module{
		forest.NewModule("sec").Controllers(&securityCtrl{}),
	})
	ta.App().Use(
		forest.Helmet(),
		forest.CORS(forest.CORSConfig{
			AllowOriginFunc:  func(origin string) bool { return strings.HasSuffix(origin, ".forest.dev") },
			AllowCredentials: true,
		}),
	)
	ta.Get("/csrf-token").Header("Origin", "https://app.forest.dev").Do().
		ExpectStatus(http.StatusOK).
		ExpectHeader("X-Content-Type-Options", "nosniff").
		ExpectHeader("X-Frame-Options", "DENY").
		ExpectHeader("Cross-Origin-Opener-Policy", "same-origin").
		ExpectHeaderContains("Strict-Transport-Security", "max-age=").
		ExpectHeaderContains("Content-Security-Policy", "default-src 'self'").
		ExpectHeader("Access-Control-Allow-Origin", "https://app.forest.dev").
		ExpectHeader("Access-Control-Allow-Credentials", "true")

	// Disallowed origin gets no Access-Control-Allow-Origin header
	evilRes := ta.Get("/csrf-token").Header("Origin", "https://evil.example").Do().ExpectStatus(http.StatusOK)
	if got := evilRes.Rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected disallowed origin rejected, got ACAO=%q", got)
	}

	// 2. Live CSRF Double-Submit Cookie flow over real HTTP with cookie jar
	suite := e2e.Start(t, app)
	// POST without CSRF cookie/header -> 403 Forbidden
	suite.Post("/submit").Do().ExpectStatus(http.StatusForbidden)
	// Exempt webhook path bypasses CSRF -> 200 OK
	suite.Post("/webhooks/stripe").Do().ExpectOK()
	// GET mints HMAC-signed CSRF cookie & returns token
	var csrfToken string
	suite.Get("/csrf-token").Do().ExpectOK().CaptureJSONPath("$.csrf", &csrfToken)
	if csrfToken == "" {
		t.Fatalf("expected non-empty CSRF token")
	}
	// POST with cookie jar but missing/wrong X-CSRF-Token header -> 403
	suite.Post("/submit").Header("X-CSRF-Token", "tampered.token").Do().ExpectStatus(http.StatusForbidden)
	// POST with matching cookie + X-CSRF-Token header -> 200 OK
	suite.Post("/submit").Header("X-CSRF-Token", csrfToken).Do().ExpectOK().ExpectJSONPath("$.submitted", true)

	// 3. ThrottleGuard allows 2 burst requests and returns 429 on 3rd
	suite.Get("/limited").Do().ExpectOK().ExpectHeader("X-RateLimit-Limit", "2")
	suite.Get("/limited").Do().ExpectOK()
	suite.Get("/limited").Do().ExpectStatus(http.StatusTooManyRequests).ExpectHeaderContains("Retry-After", "")
}
