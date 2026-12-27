# Manage browser session state

Save a trip draft across browser requests, rotate its cookie when the traveler confirms the trip, and discard the draft when they leave. Use a local store for development or a shared SQL or Redis store across replicas.

## Attach typed session middleware

The optional `session` package is available in the checkout after v0.8.0. The browser receives a random 256-bit identifier. The server uses a SHA-256 digest of that identifier to find the state. Build one manager at startup. The example accepts a `session.Store` so you can select the backend independently of your routes.

```go
// Requires Forest after v0.8.0.
package example

import (
	"errors"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/session"
)

type TripDraft struct {
	Step  int      `json:"step"`
	Trail string   `json:"trail"`
	Gear  []string `json:"gear"`
}

func NewTripPlanner(store session.Store, secret string, allowHTTP bool) (*forest.App, error) {
	mgr, err := session.New[TripDraft](session.Config{
		Store:             store,
		CookieName:        "forest_sid",
		Secret:            secret, // optional AES-256-GCM encryption at rest (>= 16 bytes)
		IdleTTL:           30 * time.Minute,
		AbsoluteTTL:       12 * time.Hour,
		Sliding:           true,
		AllowInsecureHTTP: allowHTTP, // leave false in production (Secure: true by default)
	})
	if err != nil {
		return nil, err
	}

	app := forest.New(nil).Use(mgr.Middleware())
	app.Router().POST("/planner/step1", func(c *forest.Ctx) error {
		s, _ := session.FromCtx[TripDraft](c)
		s.Set(TripDraft{Step: 1, Trail: "North Loop", Gear: []string{"map"}})
		return c.OK(s.Data())
	})
	app.Router().POST("/planner/confirm", func(c *forest.Ctx) error {
		s, _ := session.FromCtx[TripDraft](c)
		if d, active := s.Get(); !active || d.Step != 1 {
			return forest.Conflict("start a trip before confirming")
		}
		s.Update(func(d *TripDraft) {
			d.Step = 2
			d.Gear = append(d.Gear, "headlamp")
		})
		// Rotate the cookie ID across workflow or privilege transitions.
		s.Rotate()
		if err := s.Save(); err != nil {
			if errors.Is(err, session.ErrConflict) {
				return forest.Conflict("reload the current draft")
			}
			return forest.ServiceUnavailable("cannot save the trip")
		}
		return c.OK(s.Data())
	})
	app.Router().POST("/planner/reset", func(c *forest.Ctx) error {
		s, _ := session.FromCtx[TripDraft](c)
		// Delete server state and emit an expired cookie immediately.
		s.Revoke()
		return c.NoContent()
	})
	return app, nil
}
```

For a local test, call `NewTripPlanner(session.NewMemoryStore(), "", true)`. Send a POST to `/planner/step1` and pass the returned cookie to `/planner/confirm`. Confirmation returns a new cookie and invalidates the first one. With the replacement cookie, a POST to `/planner/reset` removes the draft.

## Choose a shared store

| Deployment | Setup | Concurrency guarantee |
| --- | --- | --- |
| Single process | `session.NewMemoryStore()` or `session.FromCacheStore(cache.NewMemory(), "drafts")` | Managers in this process compare each pending write with the record originally read under a lock for that key. |
| Multiple replicas | `session.FromCASStore(store, "drafts")` | The shared SQL or Redis backend atomically compares the original record before changing or deleting it. |

Plain cache stores require strongly consistent reads and a single writer process. Process-local locks cannot coordinate independent servers. A tiered cache can serve revoked state from another replica's local copy, so keep it out of the session path. Use a dedicated namespace for browser data. Set the same cookie settings, namespace and encryption secret on each replica.

For SQL, create the table once during deployment and connect each replica to that database. Pass the returned store to `NewTripPlanner`.

```go
// Requires Forest after v0.8.0.
package example

import (
	"context"
	"database/sql"

	"github.com/nuulabhq/goforest/blueprint/services"
	"github.com/nuulabhq/goforest/session"
)

func TripStore(ctx context.Context, db *sql.DB) (session.Store, error) {
	backend, err := services.NewSQLSessionStore(db, "postgres", "browser")
	if err != nil {
		return nil, err
	}
	if err := backend.AutoMigrate(ctx); err != nil {
		return nil, err
	}
	return session.FromCASStore(backend, "drafts"), nil
}
```

For Redis, construct the backend with `services.NewRedisSessionStore(client, "browser")`, check its error, and pass it to the same `session.FromCASStore(backend, "drafts")` adapter.

## Handle concurrent requests and errors

Call `s.Save()` before sending headers to inspect an error or retry a transient failure yourself. An unchanged session only saves once per request, including when sliding renewal is enabled. Otherwise, pending changes commit on the first response write or flush, or when the handler returns successfully without writing. Calling `Save` after the response starts returns `session.ErrResponseStarted`.

If two tabs load the same draft, one may change or clear it while the other tab is still saving. A stale write or sliding renewal returns `session.ErrConflict`. Reload state before deciding whether to retry. A stale request cannot republish the old ID. Rotation invalidates the original before writing the replacement, so a failed replacement may require a fresh session.

| Event | Middleware behavior |
| --- | --- |
| Original state changed or expired during a save | Returns HTTP 409 on automatic commit. |
| Serialized record exceeds `MaxBytes` | Returns HTTP 413 on automatic commit. |
| Failed store read | Returns HTTP 503 before the handler runs, preserving the original cookie for a retry. |
| Failed automatic store write or revocation | Returns HTTP 503 and suppresses the success body. |
| Handler returns an error before committing | Discards pending changes and still applies an explicit revocation. |

An explicit save that succeeded before a handler error remains committed. Finish validating inputs before saving. The middleware adds `Vary: Cookie` for anonymous visitors too. Set `Cache-Control: private, no-store` on responses with private draft data.

## Secure cookie defaults and expiry rules

`session.Config` applies conservative defaults when you omit these fields.

| Setting | Default | Behavior |
| --- | --- | --- |
| `HttpOnly` | Always `true` | Blocks JavaScript from reading the session ID cookie. |
| `Secure` | `true` (`AllowInsecureHTTP: false`) | Sends the cookie only over HTTPS unless local plaintext HTTP is explicitly opted in. |
| `SameSite` | `http.SameSiteLaxMode` | Mitigates cross-site request forgery on top-level navigation. `SameSite=None` is rejected unless `Secure` is enabled. |
| `IdleTTL` | `30m` | Expires inactive sessions. Set `Sliding: true` to extend on reads. |
| `AbsoluteTTL` | `24h` | Hard ceiling from creation time so sliding renewal cannot keep a session alive indefinitely. |
| `MaxBytes` | `64 KiB` | Bounds serialized payload size per session record. |

The default in-memory cache caps the entry count at 10,000. Select an appropriate entry count and record-size limit together. For example, 10,000 records at 64 KiB each can occupy about 625 MiB before cache overhead.

## Keep identity separate from workflow state

Browser session state holds temporary UI data such as wizard steps or flash notices. Keep user authentication and authorization in [auth.JWTGuard](/docs/security-auth/jwt-guard), [Passport](/docs/security-auth/passport) or [refresh tokens](/docs/security-auth/refresh-tokens).

- Call `s.Rotate()` whenever a browser transitions between anonymous and authenticated workflows so a pre-login session identifier cannot be reused.
- Call `s.Revoke()` on sign-out or workflow cancellation to delete the server record and expire the browser cookie. Use `mgr.RevokeID(ctx, id)` for out-of-band administrative revocation. Calling `Set` or `Update` after `Revoke` issues a fresh ID with a new creation time and lifetime.
- Pair cookie-backed state mutations with `forest.CSRF()` when accepting browser `POST`, `PUT`, `PATCH` or `DELETE` requests.

## Verify rotation and revocation

Save this test as `session_flow_test.go` and run `go test -race -v session_flow_test.go`. It runs against an in-memory store with no external services.

```go
// Requires Forest after v0.8.0.
package example_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/session"
)

func TestSessionRotateAndRevoke(t *testing.T) {
	type Draft struct {
		Step int `json:"step"`
	}
	mgr, err := session.New[Draft](session.Config{
		Store:   session.FromCacheStore(cache.NewMemory(), "drafts"),
		IdleTTL: 15 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}

	app := forest.New(nil).Use(mgr.Middleware())
	app.Router().POST("/start", func(c *forest.Ctx) error {
		s, _ := session.FromCtx[Draft](c)
		s.Set(Draft{Step: 1})
		return c.OK(s.Data())
	})
	app.Router().POST("/rotate", func(c *forest.Ctx) error {
		s, _ := session.FromCtx[Draft](c)
		s.Update(func(d *Draft) { d.Step = 2 })
		s.Rotate()
		return c.OK(s.Data())
	})
	app.Router().GET("/state", func(c *forest.Ctx) error {
		s, _ := session.FromCtx[Draft](c)
		d, ok := s.Get()
		return c.OK(map[string]any{"active": ok, "step": d.Step})
	})
	if err := app.Init(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Start a session and confirm HttpOnly + Secure defaults.
	r1 := httptest.NewRecorder()
	app.ServeHTTP(r1, httptest.NewRequest(http.MethodPost, "/start", nil))
	cookies1 := r1.Result().Cookies()
	if len(cookies1) != 1 || !cookies1[0].HttpOnly || !cookies1[0].Secure {
		t.Fatalf("expected secure HttpOnly cookie, got %+v", cookies1)
	}

	// Rotate the session ID and verify the old cookie no longer loads state.
	req2 := httptest.NewRequest(http.MethodPost, "/rotate", nil)
	req2.AddCookie(cookies1[0])
	r2 := httptest.NewRecorder()
	app.ServeHTTP(r2, req2)
	cookies2 := r2.Result().Cookies()
	if len(cookies2) != 1 || cookies2[0].Value == cookies1[0].Value {
		t.Fatalf("expected rotated session ID")
	}

	staleReq := httptest.NewRequest(http.MethodGet, "/state", nil)
	staleReq.AddCookie(cookies1[0])
	staleRec := httptest.NewRecorder()
	app.ServeHTTP(staleRec, staleReq)
	if !strings.Contains(staleRec.Body.String(), `"active":false`) {
		t.Fatalf("expected old cookie inactive, got %s", staleRec.Body.String())
	}
}
```

If a browser omits the session cookie over local `http://localhost`, confirm `AllowInsecureHTTP: true` is set only for local development. If a session stops extending on activity, check whether `AbsoluteTTL` has elapsed or `Sliding` is still disabled.
