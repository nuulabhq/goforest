package main

import (
	"bytes"
	"compress/zlib"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/e2e"
)

func TestForestEdgeE2E(t *testing.T) {
	// 1. Upstream HTTP Pricing Service that fails first call with 503 then succeeds 200 to verify httpclient retries
	var pricingAttempts atomic.Int64
	pricingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := pricingAttempts.Add(1)
		if n == 1 {
			http.Error(w, "pricing service warming up", http.StatusServiceUnavailable)
			return
		}
		uid := strings.TrimPrefix(r.URL.Path, "/pricing/")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(PricingQuote{
			UserID:      uid,
			Currency:    "USD",
			DiscountPct: 20.0,
			CreditCents: 15000,
			PlanSummary: "Enterprise annual volume pricing with multi-region edge discount",
		})
	}))
	defer pricingSrv.Close()

	fe, err := NewForestEdgeApp(t.Context(), AppConfig{
		PricingBaseURL: pricingSrv.URL,
		PricingRetries: 3,
		RetryWait:      10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewForestEdgeApp: %v", err)
	}
	defer fe.Close(t.Context())

	suite := e2e.Start(t, fe.App)

	// 2. Aggregated dashboard combines TCP Users + HTTP/2 gRPC Orders + retried httpclient Pricing
	dash := suite.Get("/api/dashboard/usr_1").
		Header("Origin", "https://console.forestedge.dev").
		Do().
		ExpectOK().
		ExpectHeader("X-Content-Type-Options", "nosniff").
		ExpectHeader("X-Frame-Options", "DENY").
		ExpectHeader("Access-Control-Allow-Origin", "https://console.forestedge.dev").
		ExpectHeader("Access-Control-Allow-Credentials", "true").
		ExpectJSONPath("$.user.name", "Ada Lovelace").
		ExpectJSONPath("$.order_count", float64(2)).
		ExpectJSONPath("$.total_spent_cents", float64(34800)).
		ExpectJSONPath("$.pricing.discount_pct", float64(20))

	if dash.Headers.Get("X-Request-ID") == "" {
		t.Fatalf("expected X-Request-ID header")
	}
	if pricingAttempts.Load() < 2 {
		t.Fatalf("expected httpclient to retry transient 503 from pricing service, got %d attempts", pricingAttempts.Load())
	}

	// Verify disallowed origin is NOT echoed by dynamic CORS
	evilResp := suite.Get("/api/dashboard/usr_1").
		Header("Origin", "https://untrusted.example.com").
		Do().
		ExpectOK()
	if got := evilResp.Headers.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("disallowed origin should not get Access-Control-Allow-Origin, got %q", got)
	}

	// 3. Downstream TCP RPCError 404 propagates cleanly as HTTP 404
	suite.Get("/api/dashboard/usr_missing").Do().
		ExpectStatus(http.StatusNotFound).
		ExpectBodyContains("not found")

	// 4. Verify Accept-Encoding: deflate compresses the dashboard response
	defResp := suite.Get("/api/dashboard/usr_1").
		Header("Accept-Encoding", "deflate").
		Do().
		ExpectOK().
		ExpectHeader("Content-Encoding", "deflate")

	zr, err := zlib.NewReader(bytes.NewReader(defResp.Body))
	if err != nil {
		t.Fatalf("zlib.NewReader on deflate response failed: %v", err)
	}
	decompressed, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil {
		t.Fatalf("reading deflate stream failed: %v", err)
	}
	if !strings.Contains(string(decompressed), "Ada Lovelace") || !strings.Contains(string(decompressed), "Forest Cloud Dedicated Cluster") {
		t.Fatalf("unexpected decompressed deflate body: %s", string(decompressed))
	}

	// 5. Verify async users.viewed event was delivered over live TCP to Users microservice
	e2e.Eventually(t, 3*time.Second, 20*time.Millisecond, func() error {
		if fe.UsersSvc.ViewedCount() < 1 {
			return fmt.Errorf("expected users.viewed count >= 1, got %d", fe.UsersSvc.ViewedCount())
		}
		last, ok := fe.UsersSvc.LastViewed()
		if !ok || last.UserID != "usr_1" {
			return fmt.Errorf("unexpected last viewed event: %+v (ok=%t)", last, ok)
		}
		return nil
	})

	// 6. Verify OpenAPI & observability endpoints
	suite.AssertOpenAPIValid()
	suite.Get("/metrics").Do().ExpectOK().ExpectBodyContains("http_requests_total")
}

func BenchmarkForestEdgeDashboard(b *testing.B) {
	pricingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"user_id":"usr_1","currency":"USD","discount_pct":20,"credit_cents":15000,"plan_summary":"Enterprise"}`))
	}))
	b.Cleanup(pricingSrv.Close)

	fe, err := NewForestEdgeApp(b.Context(), AppConfig{
		PricingBaseURL: pricingSrv.URL,
	})
	if err != nil {
		b.Fatalf("NewForestEdgeApp: %v", err)
	}
	b.Cleanup(func() { _ = fe.Close(b.Context()) })

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		fe.App.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/dashboard/usr_1", nil))
		if rec.Code != http.StatusOK {
			b.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	}
}
