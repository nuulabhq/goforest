package metrics

import (
	"runtime"
	"time"

	"github.com/nuulabhq/goforest"
)

// RefreshRuntime updates the process uptime, heap memory bytes, and goroutine
// count gauges from the Go runtime. Called automatically by Metrics.Handler().
func (m *Metrics) RefreshRuntime() {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	if !m.startedAt.IsZero() && m.Uptime != nil {
		m.Uptime.Set(time.Since(m.startedAt).Seconds())
	}
	if m.MemoryUsage != nil {
		m.MemoryUsage.Set(float64(ms.HeapAlloc))
	}
	if m.GoroutineCount != nil {
		m.GoroutineCount.Set(float64(runtime.NumGoroutine()))
	}
}

// Interceptor records HTTP request count, error count, in-flight concurrency,
// and latency histogram into m for every Forest route.
func Interceptor(m *Metrics) forest.Interceptor {
	if m == nil {
		m = DefaultMetrics
	}
	return forest.InterceptorFunc(func(ctx *forest.Ctx, next forest.HandlerFunc) error {
		start := time.Now()
		m.HTTPInFlight.Inc()
		defer m.HTTPInFlight.Dec()

		err := next(ctx)
		m.HTTPRequests.Inc()
		m.HTTPDuration.ObserveDuration(start)

		status := ctx.StatusCode()
		if err != nil && !ctx.Written() {
			status = forest.AsHTTPError(err).Status
		}
		if err != nil || status >= 400 {
			m.HTTPErrors.Inc()
		}
		return err
	})
}
