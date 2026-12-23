package metrics

import (
	"github.com/nuulabhq/goforest"
)

type metricsController struct {
	m    *Metrics
	path string
}

func (c *metricsController) Routes(r *forest.Router) {
	p := c.path
	if p == "" {
		p = "/metrics"
	}
	r.GET(p, c.m.Handler()).Summary("Prometheus metrics").Tags("Observability")
}

// Module creates a global Forest MetricsModule providing *metrics.Metrics and
// mounting the Prometheus exposition endpoint (defaults to "/metrics").
func Module(m *Metrics, endpoint ...string) *forest.Module {
	if m == nil {
		m = NewMetrics()
	}
	path := "/metrics"
	if len(endpoint) > 0 && endpoint[0] != "" {
		path = endpoint[0]
	}
	return forest.NewModule("metrics").
		Global().
		SkipGlobalPrefix().
		Providers(forest.Value(m)).
		Controllers(&metricsController{m: m, path: path})
}
