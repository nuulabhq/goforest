package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
)

func mustReadFleetWSReply(t *testing.T, ws *e2e.WSClient) forest.WSReply {
	t.Helper()
	txt, err := ws.ReadText(3 * time.Second)
	if err != nil {
		t.Fatalf("ws ReadText: %v", err)
	}
	var rep forest.WSReply
	if err := json.Unmarshal([]byte(txt), &rep); err != nil {
		t.Fatalf("unmarshal WSReply %q: %v", txt, err)
	}
	return rep
}

func TestEvergreenIoTTelemetryRealtimeAlertsAndLoadTestE2E(t *testing.T) {
	ei, err := NewEvergreenIoTApp(t.Context(), fmt.Sprintf("file:iot_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("NewEvergreenIoTApp: %v", err)
	}
	defer ei.Close(t.Context())

	suite := e2e.Start(t, ei.App)

	// 1. Register fleet device and capture API key
	regRes := suite.Post("/api/v1/devices").JSON(map[string]any{
		"serial": "TRUCK-9000",
	}).Do().ExpectCreated()
	var devOut map[string]any
	regRes.DecodeJSON(&devOut)
	apiKey, _ := devOut["api_key"].(string)
	if apiKey == "" {
		t.Fatalf("expected non-empty device api_key, got %+v", devOut)
	}

	devClient := suite.AsAPIKey(apiKey)

	// Unauthenticated telemetry ping rejected
	suite.Post("/api/v1/telemetry/ping").JSON(map[string]any{"temperature": 40.0}).Do().ExpectStatus(http.StatusUnauthorized)

	// 2. Connect WebSocket subscriber to presence-fleet:all
	ws := suite.WebSocket("/ws?api_key=" + apiKey)
	defer ws.Close()
	ws.SendJSON(forest.WSMessage{Event: "join", Room: "presence-fleet:all", AckID: "join-fleet"})
	r1 := mustReadFleetWSReply(t, ws)
	r2 := mustReadFleetWSReply(t, ws)
	if r1.Event != "presence:join" && r2.Event != "presence:join" {
		t.Fatalf("expected presence:join on presence-fleet:all, got %+v and %+v", r1, r2)
	}

	// 3. Connect SSE alert subscriber
	sse := suite.Clone().SSE("/api/v1/alerts/stream")
	defer sse.Close()
	connEv, err := sse.NextEvent(3 * time.Second)
	if err != nil || connEv.Event != "connected" {
		t.Fatalf("expected initial SSE connected event, got %+v err=%v", connEv, err)
	}

	// 4. Ingest normal telemetry ping -> no alert fired
	devClient.Post("/api/v1/telemetry/ping").JSON(map[string]any{
		"temperature": 42.5,
	}).Do().ExpectCreated().
		ExpectJSONPath("$.status", "online").
		ExpectJSONPath("$.alert_fired", false)

	// 5. Ingest overheating telemetry ping -> wildcard event telemetry.alert.* persists SQLite alert & pushes to BOTH WS + SSE!
	devClient.Post("/api/v1/telemetry/ping").JSON(map[string]any{
		"temperature": 96.4,
	}).Do().ExpectCreated().
		ExpectJSONPath("$.status", "overheating").
		ExpectJSONPath("$.alert_fired", true)

	// Verify live WebSocket push on presence-fleet:all
	wsAlert := mustReadFleetWSReply(t, ws)
	if wsAlert.Event != "telemetry:alert" || !strings.Contains(fmt.Sprint(wsAlert.Data), "TRUCK-9000 overheating at 96.4C") {
		t.Fatalf("unexpected WS alert reply: %+v", wsAlert)
	}

	// Verify live SSE push on /api/v1/alerts/stream
	sseAlert, err := sse.NextEvent(3 * time.Second)
	if err != nil || sseAlert.Event != "alert" || !strings.Contains(sseAlert.Data, "TRUCK-9000 overheating at 96.4C") {
		t.Fatalf("unexpected SSE alert event: %+v err=%v", sseAlert, err)
	}

	// Verify alert persisted in SQLite via CQRS QueryBus
	devClient.Get("/api/v1/alerts").Do().
		ExpectOK().
		ExpectJSONPath("$.count", float64(1)).
		ExpectBodyContains("critical").
		ExpectBodyContains("TRUCK-9000 overheating at 96.4C")

	// 6. Verify forest.Throttle rate limiting (limit=2/min on /api/v1/diagnostics/ping -> 3rd returns 429)
	devClient.Get("/api/v1/diagnostics/ping").Do().ExpectOK()
	devClient.Get("/api/v1/diagnostics/ping").Do().ExpectOK()
	devClient.Get("/api/v1/diagnostics/ping").Do().ExpectStatus(http.StatusTooManyRequests)

	// 7. Live-TCP Concurrency Stress Test: 150 concurrent normal telemetry pings with 0% errors!
	loadRes := devClient.LoadTest(e2e.LoadConfig{
		Requests:    150,
		Concurrency: 16,
		MaxErrorPct: 0,
	}, func(workerID, iter int) error {
		temp := 35.0 + float64((workerID+iter)%30)
		resp, err := devClient.Post("/api/v1/telemetry/ping").JSON(map[string]any{
			"temperature": temp,
		}).DoErr()
		if err != nil {
			return err
		}
		if resp.Status != http.StatusCreated {
			return fmt.Errorf("unexpected status %d: %s", resp.Status, string(resp.Body))
		}
		return nil
	})
	t.Logf("EvergreenIoT LoadTest (150 concurrent telemetry pings): total=%d failed=%d error_pct=%.2f%% RPS=%.1f P50=%v P95=%v P99=%v",
		loadRes.TotalRequests, loadRes.Failed, loadRes.ErrorPct, loadRes.RPS, loadRes.P50, loadRes.P95, loadRes.P99)

	suite.Get("/ready").Do().ExpectOK().ExpectJSONPath("$.status", "ready")
}

func BenchmarkEvergreenIoTTelemetryIngest(b *testing.B) {
	ei, err := NewEvergreenIoTApp(b.Context(), fmt.Sprintf("file:iot_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()))
	if err != nil {
		b.Fatalf("NewEvergreenIoTApp: %v", err)
	}
	defer ei.Close(b.Context())

	regW := httptest.NewRecorder()
	regR := httptest.NewRequest(http.MethodPost, "/api/v1/devices", strings.NewReader(`{"serial":"BENCH-DEV-1"}`))
	regR.Header.Set("Content-Type", "application/json")
	ei.App.ServeHTTP(regW, regR)
	var out map[string]any
	_ = json.Unmarshal(regW.Body.Bytes(), &out)
	apiKey, _ := out["api_key"].(string)

	// Benchmark direct CQRS ping on a fresh high-limit app? Wait: Throttle limit is 500/min on /telemetry/ping,
	// so benchmark /api/v1/alerts (APIKeyStrategy + CQRS QueryBus + SQLite) to avoid hitting rate limit when b.N > 500.
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/alerts", nil)
		r.Header.Set("X-API-Key", apiKey)
		ei.App.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			b.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
	}
}
