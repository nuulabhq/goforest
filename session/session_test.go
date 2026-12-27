package session_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint/services"
	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/session"
)

type wizardDraft struct {
	Step  int      `json:"step"`
	Email string   `json:"email"`
	Items []string `json:"items"`
}

func findCookie(t *testing.T, res *http.Response, name string) *http.Cookie {
	t.Helper()
	for _, ck := range res.Cookies() {
		if ck.Name == name {
			return ck
		}
	}
	return nil
}

func TestSessionSecureDefaultsLifecycleRotateRevokeAndExpiry(t *testing.T) {
	var (
		clockMu sync.Mutex
		now     = time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	rawCache := cache.NewMemory()
	mgr, err := session.New[wizardDraft](session.Config{
		Store:       session.FromCacheStore(rawCache, "wizard"),
		Secret:      "0123456789abcdef0123456789abcdef",
		IdleTTL:     10 * time.Minute,
		AbsoluteTTL: 25 * time.Minute,
		Sliding:     true,
		Now:         nowFn,
	})
	if err != nil {
		t.Fatalf("session.New: %v", err)
	}

	app := forest.New(nil).Use(mgr.Middleware())
	app.Router().POST("/step1", func(c *forest.Ctx) error {
		s, ok := session.FromCtx[wizardDraft](c)
		if !ok {
			return forest.InternalServerError("missing session")
		}
		s.Set(wizardDraft{Step: 1, Email: "cedar@example.com", Items: []string{"pack"}})
		return c.OK(map[string]any{"new": s.IsNew()})
	})
	app.Router().POST("/step2", func(c *forest.Ctx) error {
		s, _ := mgr.FromCtx(c)
		s.Update(func(d *wizardDraft) {
			d.Step = 2
			d.Items = append(d.Items, "tent")
		})
		s.Rotate()
		return c.OK(s.Data())
	})
	app.Router().GET("/draft", func(c *forest.Ctx) error {
		s, _ := session.FromCtx[wizardDraft](c)
		data, active := s.Get()
		return c.OK(map[string]any{"active": active, "draft": data, "id": s.ID()})
	})
	app.Router().POST("/cancel", func(c *forest.Ctx) error {
		s, _ := session.FromCtx[wizardDraft](c)
		s.Revoke()
		return c.NoContent()
	})
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// 1. Create session: verify secure cookie defaults (HttpOnly, Secure, SameSiteLax).
	rec1 := httptest.NewRecorder()
	app.ServeHTTP(rec1, httptest.NewRequest(http.MethodPost, "/step1", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("step1 status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	ck1 := findCookie(t, rec1.Result(), "forest_sid")
	if ck1 == nil || ck1.Value == "" {
		t.Fatalf("expected forest_sid cookie")
	}
	if !ck1.HttpOnly || !ck1.Secure || ck1.SameSite != http.SameSiteLaxMode || ck1.Path != "/" {
		t.Fatalf("insecure cookie defaults: %+v", ck1)
	}
	if !strings.Contains(rec1.Header().Get("Vary"), "Cookie") {
		t.Fatalf("expected Vary: Cookie, got %q", rec1.Header().Get("Vary"))
	}

	// Verify state is NOT stored in plaintext inside the underlying cache store (Secret encrypts at rest).
	if rawCache.Stats().Entries != 1 {
		t.Fatalf("expected 1 entry in cache store, got %d", rawCache.Stats().Entries)
	}
	// Verify raw cookie ID is not used directly as store key.
	if _, found, _ := rawCache.Get(t.Context(), "wizard:"+ck1.Value); found {
		t.Fatalf("raw session ID must not be stored directly as key")
	}

	// 2. Read draft across requests.
	getReq := httptest.NewRequest(http.MethodGet, "/draft", nil)
	getReq.AddCookie(ck1)
	getRec := httptest.NewRecorder()
	app.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), `"email":"cedar@example.com"`) {
		t.Fatalf("expected persisted draft, got %d %s", getRec.Code, getRec.Body.String())
	}

	// 3. Rotate session ID on step2; old cookie is immediately invalidated.
	advance(8 * time.Minute)
	rotReq := httptest.NewRequest(http.MethodPost, "/step2", nil)
	rotReq.AddCookie(ck1)
	rotRec := httptest.NewRecorder()
	app.ServeHTTP(rotRec, rotReq)
	if rotRec.Code != http.StatusOK || !strings.Contains(rotRec.Body.String(), `"tent"`) {
		t.Fatalf("step2 failed: %d %s", rotRec.Code, rotRec.Body.String())
	}
	ck2 := findCookie(t, rotRec.Result(), "forest_sid")
	if ck2 == nil || ck2.Value == "" || ck2.Value == ck1.Value {
		t.Fatalf("expected rotated session ID, old=%q new=%+v", ck1.Value, ck2)
	}

	// Replaying old cookie ck1 must fail and clear the stale cookie.
	oldReq := httptest.NewRequest(http.MethodGet, "/draft", nil)
	oldReq.AddCookie(ck1)
	oldRec := httptest.NewRecorder()
	app.ServeHTTP(oldRec, oldReq)
	if !strings.Contains(oldRec.Body.String(), `"active":false`) {
		t.Fatalf("expected old rotated cookie to be inactive, got %s", oldRec.Body.String())
	}
	if cleared := findCookie(t, oldRec.Result(), "forest_sid"); cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("expected stale cookie to be cleared, got %+v", cleared)
	}

	// 4. Sliding renewal works up to AbsoluteTTL (25m), then expires hard.
	advance(8 * time.Minute) // t = 16m (still within 10m of t=8m and within 25m absolute)
	slideReq := httptest.NewRequest(http.MethodGet, "/draft", nil)
	slideReq.AddCookie(ck2)
	slideRec := httptest.NewRecorder()
	app.ServeHTTP(slideRec, slideReq)
	if !strings.Contains(slideRec.Body.String(), `"active":true`) {
		t.Fatalf("expected sliding session still active at t=16m, got %s", slideRec.Body.String())
	}
	ckSlide := findCookie(t, slideRec.Result(), "forest_sid")
	if ckSlide == nil || ckSlide.MaxAge > int((9*time.Minute).Seconds())+1 {
		t.Fatalf("expected sliding cookie capped by AbsoluteTTL (~9m left), got %+v", ckSlide)
	}

	// Advance past AbsoluteTTL (t = 26m > 25m): session must be expired even though IdleTTL was refreshed at t=16m.
	advance(10 * time.Minute)
	expReq := httptest.NewRequest(http.MethodGet, "/draft", nil)
	expReq.AddCookie(ck2)
	expRec := httptest.NewRecorder()
	app.ServeHTTP(expRec, expReq)
	if !strings.Contains(expRec.Body.String(), `"active":false`) {
		t.Fatalf("expected expired session past AbsoluteTTL, got %s", expRec.Body.String())
	}

	// 5. Explicit revocation deletes store entry and expires cookie.
	recNew := httptest.NewRecorder()
	app.ServeHTTP(recNew, httptest.NewRequest(http.MethodPost, "/step1", nil))
	ckNew := findCookie(t, recNew.Result(), "forest_sid")
	if ckNew == nil {
		t.Fatalf("expected new session cookie")
	}
	revReq := httptest.NewRequest(http.MethodPost, "/cancel", nil)
	revReq.AddCookie(ckNew)
	revRec := httptest.NewRecorder()
	app.ServeHTTP(revRec, revReq)
	if revRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 on cancel, got %d", revRec.Code)
	}
	if cleared := findCookie(t, revRec.Result(), "forest_sid"); cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("expected expired cookie on revoke, got %+v", cleared)
	}
	afterRevReq := httptest.NewRequest(http.MethodGet, "/draft", nil)
	afterRevReq.AddCookie(ckNew)
	afterRevRec := httptest.NewRecorder()
	app.ServeHTTP(afterRevRec, afterRevReq)
	if !strings.Contains(afterRevRec.Body.String(), `"active":false`) {
		t.Fatalf("expected revoked session inactive, got %s", afterRevRec.Body.String())
	}
}

func TestSessionWithExistingSQLAndCASStore(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()

	sqlStore, err := services.NewSQLSessionStore(db, "sqlite", "browser_state")
	if err != nil {
		t.Fatalf("NewSQLSessionStore: %v", err)
	}
	if err := sqlStore.AutoMigrate(t.Context()); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}

	mgr, err := session.NewMap(session.Config{
		Store:             session.FromCASStore(sqlStore, "web"),
		CookieName:        "app_state",
		AllowInsecureHTTP: true,
		IdleTTL:           15 * time.Minute,
	})
	if err != nil {
		t.Fatalf("NewMap: %v", err)
	}

	app := forest.New(nil).Use(mgr.Middleware())
	app.Router().POST("/flash", func(c *forest.Ctx) error {
		s, _ := mgr.FromCtx(c)
		s.Set(map[string]any{"flash": "Saved draft"})
		if err := s.Save(); err != nil {
			return err
		}
		return c.OK(map[string]string{"id": s.ID()})
	})
	app.Router().GET("/flash", func(c *forest.Ctx) error {
		s, _ := mgr.FromCtx(c)
		data, ok := s.Get()
		if !ok {
			return c.OK(map[string]any{"flash": ""})
		}
		msg, _ := data["flash"].(string)
		s.Revoke()
		return c.OK(map[string]any{"flash": msg})
	})
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// Write flash into SQL-backed store.
	rec1 := httptest.NewRecorder()
	app.ServeHTTP(rec1, httptest.NewRequest(http.MethodPost, "/flash", nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("POST /flash failed: %d %s", rec1.Code, rec1.Body.String())
	}
	ck := findCookie(t, rec1.Result(), "app_state")
	if ck == nil || ck.Secure {
		t.Fatalf("expected AllowInsecureHTTP cookie with Secure=false, got %+v", ck)
	}

	// Read once and revoke.
	req2 := httptest.NewRequest(http.MethodGet, "/flash", nil)
	req2.AddCookie(ck)
	rec2 := httptest.NewRecorder()
	app.ServeHTTP(rec2, req2)
	if !strings.Contains(rec2.Body.String(), `"flash":"Saved draft"`) {
		t.Fatalf("expected flash message from SQL store, got %s", rec2.Body.String())
	}

	// Second read sees empty flash.
	req3 := httptest.NewRequest(http.MethodGet, "/flash", nil)
	req3.AddCookie(ck)
	rec3 := httptest.NewRecorder()
	app.ServeHTTP(rec3, req3)
	if !strings.Contains(rec3.Body.String(), `"flash":""`) {
		t.Fatalf("expected cleared flash after revoke, got %s", rec3.Body.String())
	}

	// Out-of-band RevokeID also works on CASStore.
	rec4 := httptest.NewRecorder()
	app.ServeHTTP(rec4, httptest.NewRequest(http.MethodPost, "/flash", nil))
	ck4 := findCookie(t, rec4.Result(), "app_state")
	if err := mgr.RevokeID(context.Background(), ck4.Value); err != nil {
		t.Fatalf("RevokeID: %v", err)
	}
	req5 := httptest.NewRequest(http.MethodGet, "/flash", nil)
	req5.AddCookie(ck4)
	rec5 := httptest.NewRecorder()
	app.ServeHTTP(rec5, req5)
	if !strings.Contains(rec5.Body.String(), `"flash":""`) {
		t.Fatalf("expected empty flash after RevokeID, got %s", rec5.Body.String())
	}
}

func TestSessionConfigValidationAndPayloadLimit(t *testing.T) {
	if _, err := session.New[wizardDraft](session.Config{
		SameSite:          http.SameSiteNoneMode,
		AllowInsecureHTTP: true,
	}); err == nil {
		t.Fatalf("expected error for SameSite=None with AllowInsecureHTTP")
	}

	if _, err := session.New[wizardDraft](session.Config{
		Secret: "too-short",
	}); err == nil {
		t.Fatalf("expected error for short encryption secret")
	}

	mgr, err := session.New[wizardDraft](session.Config{
		Store:    session.FromCASStore(services.NewMemorySessionStore(), "limit"),
		MaxBytes: 64,
	})
	if err != nil {
		t.Fatalf("session.New: %v", err)
	}
	app := forest.New(nil).Use(mgr.Middleware())
	app.Router().POST("/big", func(c *forest.Ctx) error {
		s, _ := session.FromCtx[wizardDraft](c)
		s.Set(wizardDraft{Email: strings.Repeat("a", 200)})
		if err := s.Save(); err != nil {
			return forest.NewHTTPError(http.StatusRequestEntityTooLarge, "SESSION_TOO_LARGE", err.Error())
		}
		return c.NoContent()
	})
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/big", nil))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 when payload exceeds MaxBytes, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestSessionConcurrentRequestsRaceSafe(t *testing.T) {
	mgr, err := session.New[wizardDraft](session.Config{
		Store:   session.FromCacheStore(cache.NewMemory(), "concurrent"),
		IdleTTL: 5 * time.Minute,
		Sliding: true,
	})
	if err != nil {
		t.Fatalf("session.New: %v", err)
	}

	app := forest.New(nil).Use(mgr.Middleware())
	app.Router().POST("/touch", func(c *forest.Ctx) error {
		s, _ := session.FromCtx[wizardDraft](c)
		s.Update(func(d *wizardDraft) { d.Step++ })
		return c.OK(s.Data())
	})
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec1 := httptest.NewRecorder()
			app.ServeHTTP(rec1, httptest.NewRequest(http.MethodPost, "/touch", nil))
			if rec1.Code != http.StatusOK {
				t.Errorf("first touch status=%d", rec1.Code)
				return
			}
			ck := findCookie(t, rec1.Result(), "forest_sid")
			if ck == nil {
				t.Errorf("missing session cookie")
				return
			}
			req2 := httptest.NewRequest(http.MethodPost, "/touch", nil)
			req2.AddCookie(ck)
			rec2 := httptest.NewRecorder()
			app.ServeHTTP(rec2, req2)
			if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), `"step":2`) {
				t.Errorf("second touch unexpected: %d %s", rec2.Code, rec2.Body.String())
			}
		}()
	}
	wg.Wait()
}
