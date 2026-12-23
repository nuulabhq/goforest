package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/e2e"
	"github.com/nuulabhq/goforest/webhook"
)

func jsonStr(t *testing.T, resp *e2e.Response, path string) string {
	t.Helper()
	var root any
	resp.DecodeJSON(&root)
	v, ok := e2e.EvalJSONPath(root, path)
	if !ok || v == nil {
		t.Fatalf("JSONPath %q not found in %s", path, string(resp.Body))
	}
	if f, ok := v.(float64); ok {
		return fmt.Sprintf("%.0f", f)
	}
	return fmt.Sprint(v)
}

func TestTimberCartE2E(t *testing.T) {
	tc, err := NewTimberCartApp(t.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:tc_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		t.Fatalf("NewTimberCartApp: %v", err)
	}
	defer tc.Close(t.Context())

	suite := e2e.Start(t, tc.App)

	// 1. Create products from multiple vendors
	suite.Post("/api/v1/products").JSON(map[string]any{
		"sku":         "OAK-DESK-01",
		"vendor":      "NordicWood",
		"name":        "Solid Oak Standing Desk",
		"price_cents": 75000,
		"stock":       5,
	}).Do().ExpectCreated().ExpectJSONPath("$.version", float64(1))

	suite.Post("/api/v1/products").JSON(map[string]any{
		"sku":         "CEDAR-LAMP-02",
		"vendor":      "GlowCraft",
		"name":        "Cedar Desk Lamp",
		"price_cents": 12000,
		"stock":       3,
	}).Do().ExpectCreated()

	// Duplicate SKU rejected
	suite.Post("/api/v1/products").JSON(map[string]any{
		"sku":         "OAK-DESK-01",
		"vendor":      "OtherVendor",
		"name":        "Duplicate Desk",
		"price_cents": 10000,
		"stock":       1,
	}).Do().ExpectStatus(409)

	// 2. Browse hot catalog via cache.Remember (first request loads DB, second hits cache)
	suite.Get("/api/v1/catalog").Do().
		ExpectOK().
		ExpectJSONPath("$.loader_calls", float64(1)).
		ExpectBodyContains("OAK-DESK-01")

	suite.Get("/api/v1/catalog").Do().
		ExpectOK().
		ExpectJSONPath("$.loader_calls", float64(1))

	// 3. Checkout via CQRS CommandBus (Transaction + nested SAVEPOINT + promo + stock decrement)
	checkoutRes := suite.Post("/api/v1/orders/checkout").JSON(map[string]any{
		"customer_email": "buyer@forest.dev",
		"promo_code":     "FOREST10",
		"items": []map[string]any{
			{"sku": "OAK-DESK-01", "quantity": 2, "expected_version": 1},
			{"sku": "CEDAR-LAMP-02", "quantity": 1, "expected_version": 1},
		},
	}).Do().ExpectCreated()

	orderID := jsonStr(t, checkoutRes, "$.order.id")
	receiptURL := jsonStr(t, checkoutRes, "$.receipt_url")
	// Subtotal: 2*75000 + 12000 = 162000; 10% off = 16200; total = 145800
	checkoutRes.ExpectJSONPath("$.order.total_cents", float64(145800))
	checkoutRes.ExpectJSONPath("$.order.status", "pending")

	// Verify order confirmation email sent via FakeDriver
	if !tc.FakeMail.HasSentTo("buyer@forest.dev", "Confirmed") {
		t.Fatalf("expected order confirmation email to buyer@forest.dev")
	}

	// Verify catalog cache invalidated & stock decremented (5->3, 3->2) + version incremented (1->2)
	catAfter := suite.Get("/api/v1/catalog").Do().ExpectOK()
	catAfter.ExpectJSONPath("$.loader_calls", float64(2))
	catAfter.ExpectJSONPath("$.products[0].stock", float64(3))
	catAfter.ExpectJSONPath("$.products[0].version", float64(2))
	catAfter.ExpectJSONPath("$.products[1].stock", float64(2))

	// 4. Stale version rejected (optimistic locking)
	suite.Post("/api/v1/orders/checkout").JSON(map[string]any{
		"customer_email": "buyer2@forest.dev",
		"items": []map[string]any{
			{"sku": "OAK-DESK-01", "quantity": 1, "expected_version": 1},
		},
	}).Do().ExpectStatus(409)

	// 5. Oversell rejected (requested 10 when only 3 remain) + stock remains intact (nested savepoint rolled back)
	suite.Post("/api/v1/orders/checkout").JSON(map[string]any{
		"customer_email": "buyer3@forest.dev",
		"items": []map[string]any{
			{"sku": "CEDAR-LAMP-02", "quantity": 1},
			{"sku": "OAK-DESK-01", "quantity": 10},
		},
	}).Do().ExpectStatus(409)

	// Confirm CEDAR-LAMP-02 stock was NOT decremented by failed multi-item checkout
	_ = tc.Cache.Clear(t.Context())
	suite.Get("/api/v1/catalog").Do().
		ExpectOK().
		ExpectJSONPath("$.products[1].stock", float64(2))

	// 6. Standard Webhooks payment confirmation -> marks order paid + duplicate returns 409
	disp := webhook.NewDispatcher(webhook.DispatcherConfig{Secret: tc.WebhookSec, MaxRetries: 1})
	var ordIDInt int64
	_, _ = fmt.Sscanf(orderID, "%d", &ordIDInt)

	payPayload := PaymentWebhookPayload{
		OrderID:    ordIDInt,
		PaymentRef: "pi_timber_9001",
		PaidCents:  145800,
	}
	rec, err := disp.Dispatch(t.Context(), webhook.OutgoingWebhook{
		ID:      "wh_pay_001",
		URL:     suite.BaseURL() + "/webhooks/payments",
		Event:   "payment.succeeded",
		Payload: payPayload,
	})
	if err != nil || !rec.Delivered || rec.StatusCode != http.StatusCreated {
		t.Fatalf("payment webhook failed: rec=%+v err=%v", rec, err)
	}

	// Duplicate webhook-id must be rejected with 409 Conflict
	dupRec, _ := disp.Dispatch(t.Context(), webhook.OutgoingWebhook{
		ID:      "wh_pay_001",
		URL:     suite.BaseURL() + "/webhooks/payments",
		Event:   "payment.succeeded",
		Payload: payPayload,
	})
	if dupRec.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 for duplicate payment webhook, got %d", dupRec.StatusCode)
	}

	suite.Get("/api/v1/orders/" + orderID).Do().
		ExpectOK().
		ExpectJSONPath("$.status", "paid").
		ExpectJSONPath("$.payment_ref", "pi_timber_9001")

	if !tc.FakeMail.HasSentTo("buyer@forest.dev", "Payment Received") {
		t.Fatalf("expected payment confirmation email")
	}

	// 7. Download signed receipt via StreamableFile & reject tampered signature
	suite.Get(receiptURL).Do().
		ExpectOK().
		ExpectHeaderContains("Content-Disposition", "receipt-"+orderID+".txt").
		ExpectBodyContains("Status: paid").
		ExpectBodyContains("OAK-DESK-01").
		ExpectBodyContains("pi_timber_9001")

	suite.Get(receiptURL + "tampered").Do().ExpectStatus(403)
}

func BenchmarkTimberCartCachedCatalog(b *testing.B) {
	tc, err := NewTimberCartApp(b.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:tc_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		b.Fatalf("NewTimberCartApp: %v", err)
	}
	b.Cleanup(func() { _ = tc.Close(b.Context()) })

	for i := 0; i < 10; i++ {
		body, _ := json.Marshal(CreateProductReq{
			SKU:        fmt.Sprintf("BENCH-SKU-%02d", i),
			Vendor:     "BenchCo",
			Name:       fmt.Sprintf("Bench Item %d", i),
			PriceCents: 1999,
			Stock:      100,
		})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/products", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		tc.App.ServeHTTP(rec, req)
	}

	// Warm cache.Remember
	warm := httptest.NewRecorder()
	tc.App.ServeHTTP(warm, httptest.NewRequest(http.MethodGet, "/api/v1/catalog", nil))

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		tc.App.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/catalog", nil))
		if rec.Code != http.StatusOK {
			b.Fatalf("unexpected status %d", rec.Code)
		}
	}
}
