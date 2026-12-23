package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/e2e"
)

func TestTwigLinkE2E(t *testing.T) {
	tl, err := NewTwigLinkApp(t.Context(), AppConfig{
		SQLiteDSN:      fmt.Sprintf("file:twiglink_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		BurstLimit:     3,
		BurstWindow:    30 * time.Second,
		SustainedLimit: 20,
		SustainedWin:   time.Minute,
	})
	if err != nil {
		t.Fatalf("NewTwigLinkApp: %v", err)
	}
	defer tl.Close(t.Context())

	suite := e2e.Start(t, tl.App)

	// 1. Shorten a URL
	var created ShortLink
	suite.Post("/api/links").JSON(map[string]any{
		"target_url": "https://forest.dev/docs/getting-started",
		"code":       "forest1",
	}).Do().ExpectCreated().DecodeJSON(&created)

	if created.Code != "forest1" || created.TargetURL != "https://forest.dev/docs/getting-started" {
		t.Fatalf("unexpected created link: %+v", created)
	}

	// 2. Follow 302 redirect with CheckRedirect disabled (hit twice to exercise cache.Remember)
	noRedirectClient := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defer noRedirectClient.CloseIdleConnections()

	for i := 0; i < 2; i++ {
		resp, err := noRedirectClient.Get(suite.URL("/forest1"))
		if err != nil {
			t.Fatalf("redirect request %d failed: %v", i+1, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("attempt %d: expected 302 Found, got %d", i+1, resp.StatusCode)
		}
		if loc := resp.Header.Get("Location"); loc != "https://forest.dev/docs/getting-started" {
			t.Fatalf("attempt %d: unexpected Location header %q", i+1, loc)
		}
	}

	// Verify cache.Remember served the second lookup from memory
	if stats := tl.Cache.Stats(); stats.Hits < 1 {
		t.Fatalf("expected at least 1 cache hit on hot redirect, got %+v", stats)
	}

	// 3. Verify async queue worker updated clicks in SQLite via ORM Increment
	e2e.Eventually(t, 3*time.Second, 20*time.Millisecond, func() error {
		var link ShortLink
		resp, err := suite.Get("/api/links/forest1").DoErr()
		if err != nil {
			return err
		}
		if resp.Status != http.StatusOK {
			return fmt.Errorf("status %d", resp.Status)
		}
		resp.DecodeJSON(&link)
		if link.Clicks != 2 {
			return fmt.Errorf("expected clicks=2, got %d", link.Clicks)
		}
		return nil
	})

	// 4. Verify multi-tier rate limiting triggers 429 past burst limit (burst=3, 1 already used)
	suite.Post("/api/links").JSON(map[string]any{"target_url": "https://forest.dev/a"}).Do().ExpectCreated()
	suite.Post("/api/links").JSON(map[string]any{"target_url": "https://forest.dev/b"}).Do().ExpectCreated()

	throttled := suite.Post("/api/links").JSON(map[string]any{"target_url": "https://forest.dev/c"}).Do()
	throttled.ExpectStatus(http.StatusTooManyRequests)
	if throttled.Headers.Get("Retry-After") == "" || throttled.Headers.Get("X-RateLimit-Limit") == "" {
		t.Fatalf("expected rate-limit headers on 429 response, got %v", throttled.Headers)
	}

	// 5. Verify Prometheus /metrics, /api/observe/analytics, /observe, /ready, OpenAPI 3.1
	suite.AssertOpenAPIValid()
	suite.Get("/ready").Do().ExpectOK().ExpectJSONPath("$.status", "ready")
	suite.Get("/metrics").Do().ExpectOK().ExpectBodyContains("http_requests_total")
	suite.Get("/api/observe/analytics").Do().ExpectOK().ExpectBodyContains("operations")
	suite.Get("/observe").Do().ExpectOK().ExpectBodyContains("Forest Observe")
}

func BenchmarkTwigLinkHotRedirect(b *testing.B) {
	tl, err := NewTwigLinkApp(b.Context(), AppConfig{
		SQLiteDSN:      fmt.Sprintf("file:twiglink_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		BurstLimit:     10000,
		SustainedLimit: 100000,
	})
	if err != nil {
		b.Fatalf("NewTwigLinkApp: %v", err)
	}
	b.Cleanup(func() { _ = tl.Close(b.Context()) })

	// Create and warm the cache entry
	createRec := httptest.NewRecorder()
	createReq := httptest.NewRequest(http.MethodPost, "/api/links", strings.NewReader(`{"target_url":"https://forest.dev/bench","code":"bench1"}`))
	createReq.Header.Set("Content-Type", "application/json")
	tl.App.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		b.Fatalf("seed link failed: %d %s", createRec.Code, createRec.Body.String())
	}

	warmRec := httptest.NewRecorder()
	tl.App.ServeHTTP(warmRec, httptest.NewRequest(http.MethodGet, "/bench1", nil))
	if warmRec.Code != http.StatusFound {
		b.Fatalf("warm redirect failed: %d", warmRec.Code)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		tl.App.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/bench1", nil))
		if rec.Code != http.StatusFound {
			b.Fatalf("expected 302, got %d", rec.Code)
		}
	}
}
