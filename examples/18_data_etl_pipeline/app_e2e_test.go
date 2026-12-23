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
)

func TestTimberETLBatchWorkflowCompactionAndStreamE2E(t *testing.T) {
	te, err := NewTimberETLApp(t.Context(), fmt.Sprintf("file:etl_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("NewTimberETLApp: %v", err)
	}
	defer te.Close(t.Context())

	suite := e2e.Start(t, te.App)

	// 1. Bulk ingest 25 raw events across 3 sources (web: 10, mobile: 9, iot: 6) via CreateBatch
	sources := []string{"web", "mobile", "iot"}
	batch := make([]map[string]any, 0, 25)
	for i := 0; i < 25; i++ {
		src := sources[i%len(sources)]
		if i == 24 {
			src = "web" // web=9+1=10? Let's make exact deterministic counts: i%3 -> 0:9,1:8,2:8
		}
		src = "web"
		if i >= 10 && i < 19 {
			src = "mobile"
		} else if i >= 19 {
			src = "iot"
		}
		batch = append(batch, map[string]any{
			"source":       src,
			"payload_json": fmt.Sprintf(`{"seq":%d,"source":"%s","ok":true}`, i+1, src),
		})
	}

	suite.Post("/api/v1/events/batch").JSON(map[string]any{
		"events": batch,
	}).Do().ExpectCreated().ExpectJSONPath("$.inserted", float64(25))

	// 2. Run parallel ETL workflow (validate + profile in parallel -> checkpoint -> enqueue jobs)
	wfRes := suite.Post("/api/v1/etl/run").Do().ExpectCreated()
	wfRes.ExpectJSONPath("$.status", "completed").
		ExpectJSONPath("$.valid_json_count", float64(25)).
		ExpectJSONPath("$.distinct_sources", float64(3)).
		ExpectJSONPath("$.jobs_enqueued", float64(5)).
		ExpectBodyContains("post_parallel_validation")

	// 3. Wait for background queue worker pool to process all 25 events in SQLite
	e2e.Eventually(t, 5*time.Second, 25*time.Millisecond, func() error {
		got := te.ProcessedCount.Load()
		if got < 25 {
			return fmt.Errorf("processed %d/25 events", got)
		}
		return nil
	})

	// 4. Trigger scheduled compaction immediately via Scheduler.RunNow
	if err := te.Scheduler.RunNow(t.Context(), "compact_daily_metrics"); err != nil {
		t.Fatalf("Scheduler.RunNow: %v", err)
	}

	// 5. Verify DailyMetric totals persisted in SQLite (web=10, mobile=9, iot=6, grand_total=25)
	mRes := suite.Get("/api/v1/metrics/daily").Do().ExpectOK()
	mRes.ExpectJSONPath("$.compaction_runs", float64(1)).
		ExpectJSONPath("$.grand_total", float64(25))

	var mOut struct {
		Metrics []DailyMetric `json:"metrics"`
	}
	mRes.DecodeJSON(&mOut)
	bySrc := map[string]int64{}
	for _, m := range mOut.Metrics {
		bySrc[m.Source] = m.TotalCount
	}
	if bySrc["web"] != 10 || bySrc["mobile"] != 9 || bySrc["iot"] != 6 {
		t.Fatalf("unexpected DailyMetric totals: %+v", bySrc)
	}

	// 6. Stream exported events via zero-buffer orm.StreamBatches NDJSON
	expRes := suite.Get("/api/v1/events/export").Do().
		ExpectOK().
		ExpectHeaderContains("Content-Type", "application/x-ndjson")

	lines := strings.Split(strings.TrimSpace(string(expRes.Body)), "\n")
	if len(lines) != 25 {
		t.Fatalf("expected 25 NDJSON lines from StreamBatches export, got %d", len(lines))
	}
	for i, line := range lines {
		var ev RawEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("invalid NDJSON line %d: %v (%q)", i, err, line)
		}
		if !ev.Processed {
			t.Fatalf("expected exported event %d to be marked processed=true", ev.ID)
		}
	}

	// 7. Verify Prometheus /metrics and readiness
	suite.Get("/metrics").Do().ExpectOK().ExpectBodyContains("http_requests_total")
	suite.Get("/ready").Do().ExpectOK().ExpectJSONPath("$.status", "ready")
}

func BenchmarkTimberETLStreamBatchesExport(b *testing.B) {
	te, err := NewTimberETLApp(b.Context(), fmt.Sprintf("file:etl_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()))
	if err != nil {
		b.Fatalf("NewTimberETLApp: %v", err)
	}
	defer te.Close(b.Context())

	events := make([]RawEvent, 25)
	for i := range events {
		events[i] = RawEvent{
			Source:      "bench",
			PayloadJSON: fmt.Sprintf(`{"i":%d}`, i),
			Processed:   true,
		}
	}
	if _, err := te.RawEvents.CreateBatch(b.Context(), events); err != nil {
		b.Fatalf("CreateBatch: %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/events/export", nil)
		te.App.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			b.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
	}
}
