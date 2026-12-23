package metrics_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nuulabhq/goforest/metrics"
)

func TestMetrics_FormatAndHandler(t *testing.T) {
	m := metrics.NewMetrics()
	m.JobsEnqueued.Add(42)
	m.QueueDepth.Set(123)
	m.JobDuration.Observe(0.5)

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, req)

	body := rec.Body.String()
	if !strings.Contains(body, "forest_jobs_enqueued_total 42\n") {
		t.Fatalf("expected 'forest_jobs_enqueued_total 42', got:\n%s", body)
	}
	if !strings.Contains(body, "forest_queue_depth 123\n") {
		t.Fatalf("expected 'forest_queue_depth 123', got:\n%s", body)
	}
	if !strings.Contains(body, "forest_job_duration_seconds_sum 0.5\n") {
		t.Fatalf("expected 'forest_job_duration_seconds_sum 0.5', got:\n%s", body)
	}
}

func TestMetrics_Concurrent(t *testing.T) {
	m := metrics.NewMetrics()
	var wg sync.WaitGroup

	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.JobsEnqueued.Inc()
			m.WorkersActive.Add(1)
			m.WorkersActive.Dec()
			m.JobDuration.Observe(0.1)
			_ = m.JobsEnqueued.Value()
			_ = m.JobDuration.Avg()
		}()
	}
	wg.Wait()

	if got := m.JobsEnqueued.Value(); got != 50 {
		t.Fatalf("expected 50, got %v", got)
	}
}
