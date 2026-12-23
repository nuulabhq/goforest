package observe

import (
	"context"
	"net/http"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/trace"
)

// ModuleOptions configures the Forest Observe APM & Devtools module.
type ModuleOptions struct {
	Collector *Collector
	// MountUI mounts the embedded Forest Observe & Devtools Dashboard at UIPath (default true).
	MountUI *bool
	// UIPath is the dashboard URL (default "/observe").
	UIPath string
	// SetGlobal installs Collector as the process-wide trace.Recorder (default true).
	SetGlobal *bool
}

type observeController struct {
	collector *Collector
	app       *forest.App
	mountUI   bool
	uiPath    string
}

func (c *observeController) Routes(r *forest.Router) {
	r.GET("/api/observe/analytics", func(ctx *forest.Ctx) error {
		return ctx.OK(map[string]any{
			"operations": c.collector.Analytics(),
		})
	}).Summary("Observe Level 1: per-operation analytics").Tags("Observe")

	r.GET("/api/observe/operations", func(ctx *forest.Ctx) error {
		name := ctx.Query("name")
		if name == "" {
			return forest.BadRequest("query parameter 'name' is required")
		}
		detail, ok := c.collector.Operation(name)
		if !ok {
			return forest.NotFound("operation %q not found", name)
		}
		return ctx.OK(detail)
	}).Summary("Observe Level 2: single operation detail & executions").Tags("Observe")

	r.GET("/api/observe/executions/:trace_id", func(ctx *forest.Ctx) error {
		detail, ok := c.collector.Execution(ctx.Param("trace_id"))
		if !ok {
			return forest.NotFound("execution trace %q not found", ctx.Param("trace_id"))
		}
		return ctx.OK(detail)
	}).Summary("Observe Level 3: execution trace waterfall").Tags("Observe")

	r.GET("/api/observe/errors", func(ctx *forest.Ctx) error {
		return ctx.OK(map[string]any{
			"errors": c.collector.RecentErrors(),
		})
	}).Summary("Recent error executions").Tags("Observe")

	r.GET("/api/observe/graph", func(ctx *forest.Ctx) error {
		return ctx.OK(c.app.Graph())
	}).Summary("Devtools: live application module & route dependency graph").Tags("Observe")

	if c.mountUI {
		p := c.uiPath
		if p == "" {
			p = "/observe"
		}
		r.GET(p, func(ctx *forest.Ctx) error {
			return ctx.HTML(http.StatusOK, observeDashboardHTML)
		}).Summary("Forest Observe & Devtools Dashboard UI").Tags("Observe")
	}
}

// Module registers *observe.Collector globally, installs it as the trace.Recorder,
// and mounts the 3-zoom Observe API (/api/observe/*), Devtools Graph, and /observe UI.
func Module(opts ...ModuleOptions) *forest.Module {
	var opt ModuleOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	col := opt.Collector
	if col == nil {
		col = NewCollector(nil)
	}
	mountUI := true
	if opt.MountUI != nil {
		mountUI = *opt.MountUI
	}
	setGlobal := true
	if opt.SetGlobal != nil {
		setGlobal = *opt.SetGlobal
	}
	uiPath := opt.UIPath
	if uiPath == "" {
		uiPath = "/observe"
	}

	return forest.NewModule("observe").
		Global().
		SkipGlobalPrefix().
		Providers(
			forest.Value(col),
			forest.Value(col.TraceStore()),
		).
		Controllers(func(app *forest.App) *observeController {
			return &observeController{
				collector: col,
				app:       app,
				mountUI:   mountUI,
				uiPath:    uiPath,
			}
		}).
		OnInit(func(_ context.Context, _ *forest.Container) error {
			if setGlobal {
				trace.SetRecorder(col)
			}
			return nil
		})
}

const observeDashboardHTML = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>Forest Observe & Devtools</title>
  <style>
    :root { --bg:#0f1b17; --card:#162621; --border:#243d35; --text:#ecfdf5; --muted:#94a3b8; --accent:#10b981; --err:#ef4444; }
    * { box-sizing:border-box; }
    body { margin:0; font-family:ui-sans-serif,system-ui,sans-serif; background:var(--bg); color:var(--text); }
    header { padding:16px 28px; border-bottom:1px solid var(--border); display:flex; align-items:center; justify-content:space-between; }
    header h1 { margin:0; font-size:18px; }
    nav { display:flex; gap:8px; }
    button { background:var(--card); color:var(--text); border:1px solid var(--border); border-radius:6px; padding:7px 14px; cursor:pointer; font-weight:600; }
    button.active { background:var(--accent); color:#052e16; border-color:var(--accent); }
    main { max-width:1100px; margin:24px auto; padding:0 24px 64px; }
    table { width:100%; border-collapse:collapse; background:var(--card); border:1px solid var(--border); border-radius:8px; overflow:hidden; }
    th, td { padding:10px 14px; text-align:left; border-bottom:1px solid var(--border); font-size:13px; }
    th { color:var(--muted); font-size:11px; text-transform:uppercase; letter-spacing:0.06em; }
    .mono { font-family:ui-monospace,monospace; }
    .err { color:var(--err); }
    .ok { color:var(--accent); }
    pre { background:#0a1310; padding:14px; border-radius:8px; border:1px solid var(--border); overflow:auto; font-size:12px; }
  </style>
</head>
<body>
  <header>
    <h1>🌲 Forest Observe &amp; Devtools</h1>
    <nav>
      <button id="tab-analytics" class="active" onclick="showTab('analytics')">Analytics</button>
      <button id="tab-errors" onclick="showTab('errors')">Errors</button>
      <button id="tab-graph" onclick="showTab('graph')">App Graph</button>
    </nav>
  </header>
  <main id="content">Loading telemetry...</main>
  <script>
    async function showTab(tab) {
      document.querySelectorAll('nav button').forEach(b => b.classList.remove('active'));
      document.getElementById('tab-' + tab).classList.add('active');
      const el = document.getElementById('content');
      if (tab === 'analytics') {
        const res = await fetch('/api/observe/analytics').then(r => r.json());
        const rows = (res.operations || []).map(o =>
          '<tr><td class="mono">' + o.operation + '</td><td>' + o.kind + '</td><td>' + o.count + '</td>' +
          '<td class="' + (o.errors ? 'err' : 'ok') + '">' + o.error_rate_pct + '%</td>' +
          '<td>' + o.p50_ms + ' ms</td><td>' + o.p95_ms + ' ms</td><td>' + o.p99_ms + ' ms</td></tr>'
        ).join('');
        el.innerHTML = '<table><thead><tr><th>Operation</th><th>Kind</th><th>Count</th><th>Error %</th><th>P50</th><th>P95</th><th>P99</th></tr></thead><tbody>' +
          (rows || '<tr><td colspan="7">No spans recorded yet.</td></tr>') + '</tbody></table>';
      } else if (tab === 'errors') {
        const res = await fetch('/api/observe/errors').then(r => r.json());
        el.innerHTML = '<pre>' + JSON.stringify(res.errors || [], null, 2) + '</pre>';
      } else {
        const res = await fetch('/api/observe/graph').then(r => r.json());
        el.innerHTML = '<pre>' + JSON.stringify(res, null, 2) + '</pre>';
      }
    }
    showTab('analytics');
  </script>
</body>
</html>`
