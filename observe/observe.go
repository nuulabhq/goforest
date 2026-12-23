// Package observe provides Forest's framework-aware APM and Devtools suite
// (NestJS Observe + @nestjs/devtools-integration equivalent):
//   - Zoom Level 1 (Analytics): throughput, error rate, and p50/p95/p99 latency across all operations
//   - Zoom Level 2 (Operation): detailed breakdown, recent executions, and errors for one operation
//   - Zoom Level 3 (Execution): full trace span waterfall for any single request/job/RPC run
//   - Ready-made Health Indicators (ORMHealthCheck, RedisHealthCheck)
//   - Embedded live Observe & Devtools Dashboard UI at /observe
package observe

import (
	"context"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/orm"
	"github.com/nuulabhq/goforest/trace"
)

/* ───────────────────────── 3-Zoom APM Models ───────────────────────── */

// OperationSummary is Zoom Level 1 (Analytics): aggregate metrics for one operation.
type OperationSummary struct {
	Operation    string     `json:"operation"`
	Kind         trace.Kind `json:"kind"`
	Count        int64      `json:"count"`
	Errors       int64      `json:"errors"`
	ErrorRatePct float64    `json:"error_rate_pct"`
	AvgMs        float64    `json:"avg_ms"`
	P50Ms        float64    `json:"p50_ms"`
	P95Ms        float64    `json:"p95_ms"`
	P99Ms        float64    `json:"p99_ms"`
	LastSeen     time.Time  `json:"last_seen"`
}

// ExecutionRecord summarizes one execution of an operation.
type ExecutionRecord struct {
	TraceID    string         `json:"trace_id"`
	SpanID     string         `json:"span_id"`
	Operation  string         `json:"operation"`
	Kind       trace.Kind     `json:"kind"`
	Status     trace.Status   `json:"status"`
	DurationMs float64        `json:"duration_ms"`
	Error      string         `json:"error,omitempty"`
	StartedAt  time.Time      `json:"started_at"`
	Attrs      map[string]any `json:"attrs,omitempty"`
}

// OperationDetail is Zoom Level 2 (Operation): aggregate stats + recent runs & errors.
type OperationDetail struct {
	Summary    OperationSummary  `json:"summary"`
	Executions []ExecutionRecord `json:"executions"`
	Errors     []ExecutionRecord `json:"errors,omitempty"`
}

// ExecutionDetail is Zoom Level 3 (Execution): full ordered span waterfall for one trace.
type ExecutionDetail struct {
	TraceID         string           `json:"trace_id"`
	TotalDurationMs float64          `json:"total_duration_ms"`
	SpanCount       int              `json:"span_count"`
	HasError        bool             `json:"has_error"`
	Spans           []trace.SpanData `json:"spans"`
}

/* ───────────────────────── Collector (trace.Recorder) ───────────────────────── */

type opBucket struct {
	operation  string
	kind       trace.Kind
	count      int64
	errors     int64
	sumMs      float64
	lastSeen   time.Time
	latencies  []float64 // bounded sliding window for percentile accuracy
	executions []ExecutionRecord
	errList    []ExecutionRecord
}

// Collector aggregates spans into NestJS Observe's 3-zoom Analytics / Operation / Execution views.
type Collector struct {
	store       *trace.MemoryStore
	maxWindow   int
	maxRecent   int
	mu          sync.RWMutex
	ops         map[string]*opBucket
	recentErrs  []ExecutionRecord
}

// NewCollector creates an Observe Collector wrapping traceStore.
func NewCollector(traceStore *trace.MemoryStore) *Collector {
	if traceStore == nil {
		traceStore = trace.NewMemoryStore(1000)
	}
	return &Collector{
		store:     traceStore,
		maxWindow: 512,
		maxRecent: 50,
		ops:       make(map[string]*opBucket),
	}
}

// TraceStore returns the backing *trace.MemoryStore.
func (c *Collector) TraceStore() *trace.MemoryStore { return c.store }

// OnStart forwards span start to the backing MemoryStore.
func (c *Collector) OnStart(s trace.SpanData) {
	c.store.OnStart(s)
}

// OnEnd records completed span telemetry into both MemoryStore and per-operation analytics.
func (c *Collector) OnEnd(s trace.SpanData) {
	c.store.OnEnd(s)

	c.mu.Lock()
	defer c.mu.Unlock()

	b, ok := c.ops[s.Name]
	if !ok {
		b = &opBucket{operation: s.Name, kind: s.Kind}
		c.ops[s.Name] = b
	}
	b.count++
	b.sumMs += s.DurationMs
	b.lastSeen = s.End
	if b.lastSeen.IsZero() {
		b.lastSeen = time.Now().UTC()
	}

	b.latencies = append(b.latencies, s.DurationMs)
	if len(b.latencies) > c.maxWindow {
		b.latencies = b.latencies[len(b.latencies)-c.maxWindow:]
	}

	rec := ExecutionRecord{
		TraceID:    s.TraceID,
		SpanID:     s.SpanID,
		Operation:  s.Name,
		Kind:       s.Kind,
		Status:     s.Status,
		DurationMs: s.DurationMs,
		Error:      s.Error,
		StartedAt:  s.Start,
		Attrs:      s.Attrs,
	}
	b.executions = appendBounded(b.executions, rec, c.maxRecent)

	if s.Status == trace.StatusError || s.Error != "" {
		b.errors++
		b.errList = appendBounded(b.errList, rec, c.maxRecent)
		c.recentErrs = appendBounded(c.recentErrs, rec, c.maxRecent*2)
	}
}

// Analytics returns Zoom Level 1 aggregate metrics for every observed operation,
// sorted by total count descending.
func (c *Collector) Analytics() []OperationSummary {
	c.mu.RLock()
	defer c.mu.RUnlock()

	out := make([]OperationSummary, 0, len(c.ops))
	for _, b := range c.ops {
		out = append(out, summarizeBucket(b))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Operation < out[j].Operation
	})
	return out
}

// Operation returns Zoom Level 2 detailed metrics and recent executions for one operation.
func (c *Collector) Operation(name string) (*OperationDetail, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	b, ok := c.ops[name]
	if !ok {
		return nil, false
	}
	return &OperationDetail{
		Summary:    summarizeBucket(b),
		Executions: reverseCopy(b.executions),
		Errors:     reverseCopy(b.errList),
	}, true
}

// Execution returns Zoom Level 3 full span waterfall for a single traceID.
func (c *Collector) Execution(traceID string) (*ExecutionDetail, bool) {
	spans, ok := c.store.Trace(traceID)
	if !ok || len(spans) == 0 {
		return nil, false
	}
	var totalMs float64
	hasErr := false
	for _, sp := range spans {
		if sp.DurationMs > totalMs {
			totalMs = sp.DurationMs
		}
		if sp.Status == trace.StatusError || sp.Error != "" {
			hasErr = true
		}
	}
	return &ExecutionDetail{
		TraceID:         traceID,
		TotalDurationMs: round2(totalMs),
		SpanCount:       len(spans),
		HasError:        hasErr,
		Spans:           spans,
	}, true
}

// RecentErrors returns the most recent failing executions across all operations.
func (c *Collector) RecentErrors() []ExecutionRecord {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return reverseCopy(c.recentErrs)
}

func summarizeBucket(b *opBucket) OperationSummary {
	var errRate, avg float64
	if b.count > 0 {
		errRate = (float64(b.errors) / float64(b.count)) * 100.0
		avg = b.sumMs / float64(b.count)
	}
	sorted := append([]float64(nil), b.latencies...)
	sort.Float64s(sorted)
	return OperationSummary{
		Operation:    b.operation,
		Kind:         b.kind,
		Count:        b.count,
		Errors:       b.errors,
		ErrorRatePct: round2(errRate),
		AvgMs:        round2(avg),
		P50Ms:        round2(pctFloat(sorted, 0.50)),
		P95Ms:        round2(pctFloat(sorted, 0.95)),
		P99Ms:        round2(pctFloat(sorted, 0.99)),
		LastSeen:     b.lastSeen,
	}
}

func pctFloat(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * p)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func appendBounded(list []ExecutionRecord, rec ExecutionRecord, limit int) []ExecutionRecord {
	list = append(list, rec)
	if len(list) > limit {
		list = list[len(list)-limit:]
	}
	return list
}

func reverseCopy(in []ExecutionRecord) []ExecutionRecord {
	out := make([]ExecutionRecord, len(in))
	for i := range in {
		out[len(in)-1-i] = in[i]
	}
	return out
}

/* ───────────────────────── Ready-Made Infrastructure Health Indicators ───────────────────────── */

// ORMHealthCheck creates a readiness HealthIndicator that runs engine.Ping(ctx)
// (NestJS Terminus TypeOrmHealthIndicator equivalent).
func ORMHealthCheck(name string, engine *orm.Engine) forest.HealthIndicator {
	if name == "" {
		name = "database"
	}
	return forest.HealthCheck(name, func(ctx context.Context) error {
		return engine.Ping(ctx)
	})
}

// RedisHealthCheck creates a readiness HealthIndicator that pings Redis/DragonflyDB.
func RedisHealthCheck(name string, rdb *redis.Client) forest.HealthIndicator {
	if name == "" {
		name = "redis"
	}
	return forest.HealthCheck(name, func(ctx context.Context) error {
		return rdb.Ping(ctx).Err()
	})
}
