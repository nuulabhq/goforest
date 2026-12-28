package forest

import (
	"fmt"
	"net/http"
)

// HTTPMode controls selection at managed listener startup.
type HTTPMode string

const (
	// HTTPDefault always uses the standard net/http server.
	HTTPDefault HTTPMode = "default"
	// HTTPFast pins the supplied buffered engine, including on unmarked routes.
	HTTPFast HTTPMode = "fast"
	// HTTPAuto uses the supplied engine only on compatible listeners where
	// every reachable route declares that buffered HTTP/1.1 is sufficient.
	HTTPAuto HTTPMode = "auto"
)

// WithHTTPMode selects a managed server policy. Supply fastengine.New() as
// fast to enable the optional engine. An empty mode selects HTTPAuto, so a
// deployment can use HTTPMode(os.Getenv("FOREST_HTTP_MODE")). Without this
// option auto uses the standard server because no fast engine is supplied. The last of WithHTTPMode
// and WithHTTPEngine wins. App.ServeHTTP always uses the caller's transport.
func WithHTTPMode(mode HTTPMode, fast HTTPEngine) Option {
	if mode == "" {
		mode = HTTPAuto
	}
	return func(a *App) {
		a.httpMode, a.httpEngine = mode, fast
	}
}

// Buffered declares that the route, including its middleware, uses bounded
// request and response bodies and needs no streaming, upgrade, trailers or
// cancellation on disconnect. It remains available on the standard server.
// Mark it during registration, before initialization.
func (rb *RouteBuilder) Buffered() *RouteBuilder {
	rb.entry.info.Buffered = true
	return rb
}

// Resolve transport settings before TLS negotiation is configured. Automatic
// selection deliberately keeps TLS on net/http, including supplied TLS listeners.
func (a *App) listenerEngine(cfg ListenerConfig, sc ServerConfig) (HTTPEngine, string, error) {
	mode, engine := a.httpMode, a.httpEngine
	if cfg.Engine != nil {
		// An explicit listener engine has always overridden the app engine.
		mode, engine = "", cfg.Engine
	}
	if cfg.Mode != "" {
		mode = cfg.Mode
	}
	switch mode {
	case "":
		if engine == nil {
			return nil, "standard server", nil
		}
		if isNilValue(engine) {
			return nil, "", fmt.Errorf("forest: nil HTTP engine")
		}
		return engine, "explicit engine", checkCustomEngineServerConfig(engine, sc)
	case HTTPDefault:
		if cfg.Engine != nil {
			return nil, "", fmt.Errorf("forest: default HTTP mode conflicts with ListenerConfig.Engine")
		}
		return nil, "default mode", nil
	case HTTPFast:
		if isNilValue(engine) {
			return nil, "", fmt.Errorf("forest: fast HTTP mode requires a buffered engine")
		}
		return engine, "fast mode", checkCustomEngineServerConfig(engine, sc)
	case HTTPAuto:
		switch {
		case isNilValue(engine):
			return nil, "auto: no buffered engine supplied", nil
		case cfg.EnableH2C || sc.EnableH2C:
			return nil, "auto: h2c enabled", nil
		case !cfg.DisableTLS && (cfg.TLS || cfg.TLSConfig != nil || cfg.CertFile != "" || sc.TLSConfig != nil):
			return nil, "auto: TLS enabled", nil
		// Even an engine that accepts HTTPServerConfig cannot receive every
		// net/http hook. Preserve all standard settings in automatic mode.
		case checkCustomEngineServerConfig(nil, sc) != nil:
			return nil, "auto: standard server options required", nil
		}
		// Defer the final decision until all controllers are registered.
		return engine, "", nil
	default:
		return nil, "", fmt.Errorf("forest: unknown HTTP mode %q (want auto, default or fast)", mode)
	}
}

// Controllers, versions and fallbacks are only known after Bootstrap.
// A route match can depend on headers and predicates, so never try to
// reconstruct the routing table or predict which path a client will use.
func (p *preparedListener) selectRoutes(t *routeTree) {
	if p.engineReason != "" {
		return
	}
	if len(t.routes)+len(t.fallbacks) == 0 {
		p.engine, p.engineReason = nil, "auto: no routes"
		return
	}
	if !p.cfg.BufferedOnly {
		for _, entries := range [][]*routeEntry{t.routes, t.fallbacks} {
			for _, entry := range entries {
				if !entry.info.Buffered {
					p.engine = nil
					p.engineReason = "auto: unmarked route " + entry.info.Path
					return
				}
			}
		}
	}
	p.engineReason = "auto: buffered HTTP/1.1 routes"
}

// A filtered listener must enforce its policy on the inline path and on
// requests the engine passes through the standard HTTP adapter.
type bufferedRoutes struct{ app *App }

func (h bufferedRoutes) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.app.serve(w, newCtx(w, r, h.app.container), r.Method, r.URL.Path, true)
}

func (h bufferedRoutes) ServeBuffered(w http.ResponseWriter, r *BufferedRequest) {
	h.app.serveBuffered(w, r, true)
}
