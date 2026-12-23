// Package metrics provides Prometheus instrumentation for Forest.
package metrics

import (
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Note: This is a minimal implementation without prometheus dependency.
// To use real Prometheus, add: github.com/prometheus/client_golang

// Metrics holds all Forest metrics.
type Metrics struct {
	// Jobs
	JobsEnqueued  *Counter
	JobsDequeued  *Counter
	JobsCompleted *Counter
	JobsFailed    *Counter
	JobsRetried   *Counter
	JobsDLQ       *Counter
	JobDuration   *Histogram
	QueueDepth    *Gauge

	// Workers
	WorkersActive *Gauge
	WorkersBusy   *Gauge

	// Agents
	AgentRuns      *Counter
	AgentSteps     *Counter
	AgentToolCalls *Counter

	// Workflows
	WorkflowsStarted   *Counter
	WorkflowsCompleted *Counter
	WorkflowsFailed    *Counter
	WorkflowDuration   *Histogram

	// HTTP
	HTTPRequests *Counter
	HTTPErrors   *Counter
	HTTPInFlight *Gauge
	HTTPDuration *Histogram

	// System
	Uptime         *Gauge
	MemoryUsage    *Gauge
	GoroutineCount *Gauge

	startedAt time.Time
}

// Counter is a monotonically increasing counter.
type Counter struct {
	mu     sync.RWMutex
	name   string
	labels map[string]string
	value  float64
}

// Gauge is a value that can go up or down.
type Gauge struct {
	mu     sync.RWMutex
	name   string
	labels map[string]string
	value  float64
}

// Histogram tracks distribution of values.
type Histogram struct {
	mu      sync.RWMutex
	name    string
	labels  map[string]string
	count   uint64
	sum     float64
	counts  []uint64
	buckets []float64
}

// NewMetrics creates a new metrics instance.
func NewMetrics() *Metrics {
	return &Metrics{
		// Jobs
		JobsEnqueued:  NewCounter("forest_jobs_enqueued_total", "Total jobs enqueued"),
		JobsDequeued:  NewCounter("forest_jobs_dequeued_total", "Total jobs dequeued"),
		JobsCompleted: NewCounter("forest_jobs_completed_total", "Total jobs completed"),
		JobsFailed:    NewCounter("forest_jobs_failed_total", "Total jobs failed"),
		JobsRetried:   NewCounter("forest_jobs_retried_total", "Total jobs retried"),
		JobsDLQ:       NewCounter("forest_jobs_dlq_total", "Total jobs sent to DLQ"),
		JobDuration:   NewHistogram("forest_job_duration_seconds", "Job processing duration"),
		QueueDepth:    NewGauge("forest_queue_depth", "Current queue depth"),

		// Workers
		WorkersActive: NewGauge("forest_workers_active", "Number of active workers"),
		WorkersBusy:   NewGauge("forest_workers_busy", "Number of busy workers"),

		// Agents
		AgentRuns:      NewCounter("forest_agent_runs_total", "Total agent runs"),
		AgentSteps:     NewCounter("forest_agent_steps_total", "Total agent steps"),
		AgentToolCalls: NewCounter("forest_agent_tool_calls_total", "Total tool calls"),

		// Workflows
		WorkflowsStarted:   NewCounter("forest_workflows_started_total", "Total workflows started"),
		WorkflowsCompleted: NewCounter("forest_workflows_completed_total", "Total workflows completed"),
		WorkflowsFailed:    NewCounter("forest_workflows_failed_total", "Total workflows failed"),
		WorkflowDuration:   NewHistogram("forest_workflow_duration_seconds", "Workflow duration"),

		// HTTP
		HTTPRequests: NewCounter("forest_http_requests_total", "Total HTTP requests"),
		HTTPErrors:   NewCounter("forest_http_errors_total", "Total HTTP 4xx/5xx error responses"),
		HTTPInFlight: NewGauge("forest_http_in_flight", "Active in-flight HTTP requests"),
		HTTPDuration: NewHistogram("forest_http_request_duration_seconds", "HTTP request latency in seconds"),

		// System
		Uptime:         NewGauge("forest_uptime_seconds", "Process uptime"),
		MemoryUsage:    NewGauge("forest_memory_bytes", "Memory usage"),
		GoroutineCount: NewGauge("forest_goroutines", "Number of goroutines"),
		startedAt:      time.Now(),
	}
}

// NewCounter creates a new counter.
func NewCounter(name, help string) *Counter {
	return &Counter{name: name, labels: make(map[string]string)}
}

// NewGauge creates a new gauge.
func NewGauge(name, help string) *Gauge {
	return &Gauge{name: name, labels: make(map[string]string)}
}

// NewHistogram creates a new histogram.
func NewHistogram(name, help string) *Histogram {
	return &Histogram{
		name:    name,
		labels:  make(map[string]string),
		buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10},
	}
}

// Inc increments a counter by 1.
func (c *Counter) Inc() {
	c.mu.Lock()
	c.value++
	c.mu.Unlock()
}

// Add adds a value to a counter.
func (c *Counter) Add(v float64) {
	c.mu.Lock()
	c.value += v
	c.mu.Unlock()
}

// WithLabels returns a counter with labels.
func (c *Counter) WithLabels(labels map[string]string) *Counter {
	return &Counter{name: c.name, labels: labels, value: 0}
}

// Value returns the current value.
func (c *Counter) Value() float64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.value
}

// Set sets a gauge value.
func (g *Gauge) Set(v float64) {
	g.mu.Lock()
	g.value = v
	g.mu.Unlock()
}

// Inc increments a gauge by 1.
func (g *Gauge) Inc() {
	g.mu.Lock()
	g.value++
	g.mu.Unlock()
}

// Dec decrements a gauge by 1.
func (g *Gauge) Dec() {
	g.mu.Lock()
	g.value--
	g.mu.Unlock()
}

// Add adds to a gauge.
func (g *Gauge) Add(v float64) {
	g.mu.Lock()
	g.value += v
	g.mu.Unlock()
}

// Value returns the current value.
func (g *Gauge) Value() float64 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.value
}

// Observe records a value in the histogram.
func (h *Histogram) Observe(v float64) {
	h.mu.Lock()
	h.count++
	h.sum += v
	if h.counts == nil {
		h.counts = make([]uint64, len(h.buckets))
	}
	for i, b := range h.buckets {
		if v <= b {
			h.counts[i]++
		}
	}
	h.mu.Unlock()
}

// ObserveDuration records a duration.
func (h *Histogram) ObserveDuration(start time.Time) {
	h.Observe(time.Since(start).Seconds())
}

// Count returns the number of observations.
func (h *Histogram) Count() uint64 {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.count
}

// Sum returns the sum of observations.
func (h *Histogram) Sum() float64 {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.sum
}

// Avg returns the average.
func (h *Histogram) Avg() float64 {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.count == 0 {
		return 0
	}
	return h.sum / float64(h.count)
}

// Handler returns an HTTP handler for metrics (auto-refreshing Go runtime gauges).
func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.RefreshRuntime()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")

		// HTTP
		if m.HTTPRequests != nil {
			writeMetric(w, "forest_http_requests_total", m.HTTPRequests.Value())
			writeMetric(w, "forest_http_errors_total", m.HTTPErrors.Value())
			writeMetric(w, "forest_http_in_flight", m.HTTPInFlight.Value())
			m.HTTPDuration.write(w)
		}

		// Jobs
		writeMetric(w, "forest_jobs_enqueued_total", m.JobsEnqueued.Value())
		writeMetric(w, "forest_jobs_dequeued_total", m.JobsDequeued.Value())
		writeMetric(w, "forest_jobs_completed_total", m.JobsCompleted.Value())
		writeMetric(w, "forest_jobs_failed_total", m.JobsFailed.Value())
		writeMetric(w, "forest_jobs_retried_total", m.JobsRetried.Value())
		writeMetric(w, "forest_jobs_dlq_total", m.JobsDLQ.Value())
		writeMetric(w, "forest_queue_depth", m.QueueDepth.Value())

		// Job duration histogram
		m.JobDuration.write(w)
		m.WorkflowDuration.write(w)

		// Workers
		writeMetric(w, "forest_workers_active", m.WorkersActive.Value())
		writeMetric(w, "forest_workers_busy", m.WorkersBusy.Value())

		// Agents
		writeMetric(w, "forest_agent_runs_total", m.AgentRuns.Value())
		writeMetric(w, "forest_agent_steps_total", m.AgentSteps.Value())
		writeMetric(w, "forest_agent_tool_calls_total", m.AgentToolCalls.Value())

		// Workflows
		writeMetric(w, "forest_workflows_started_total", m.WorkflowsStarted.Value())
		writeMetric(w, "forest_workflows_completed_total", m.WorkflowsCompleted.Value())
		writeMetric(w, "forest_workflows_failed_total", m.WorkflowsFailed.Value())

		// System
		writeMetric(w, "forest_uptime_seconds", m.Uptime.Value())
		writeMetric(w, "forest_memory_bytes", m.MemoryUsage.Value())
		writeMetric(w, "forest_goroutines", m.GoroutineCount.Value())
	})
}

func writeMetric(w http.ResponseWriter, name string, value float64) {
	w.Write([]byte(name + " " + formatFloat(value) + "\n"))
}

func formatFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

// Global metrics instance
var DefaultMetrics = NewMetrics()

// Convenience functions using default metrics
func JobEnqueued()  { DefaultMetrics.JobsEnqueued.Inc() }
func JobDequeued()  { DefaultMetrics.JobsDequeued.Inc() }
func JobCompleted() { DefaultMetrics.JobsCompleted.Inc() }
func JobFailed()    { DefaultMetrics.JobsFailed.Inc() }
func JobRetried()   { DefaultMetrics.JobsRetried.Inc() }
func JobToDLQ()     { DefaultMetrics.JobsDLQ.Inc() }

func ObserveJobDuration(start time.Time) {
	DefaultMetrics.JobDuration.ObserveDuration(start)
}

func SetQueueDepth(v float64) {
	DefaultMetrics.QueueDepth.Set(v)
}

func (h *Histogram) write(w http.ResponseWriter) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	fmt.Fprintf(w, "# TYPE %s histogram\n", h.name)
	for i, b := range h.buckets {
		var n uint64
		if h.counts != nil {
			n = h.counts[i]
		}
		fmt.Fprintf(w, "%s_bucket{le=%q} %d\n", h.name, formatFloat(b), n)
	}
	fmt.Fprintf(w, "%s_bucket{le=\"+Inf\"} %d\n", h.name, h.count)
	writeMetric(w, h.name+"_count", float64(h.count))
	writeMetric(w, h.name+"_sum", h.sum)
}
