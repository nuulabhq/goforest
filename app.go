// Package forest builds Go HTTP applications, from one route to a set of
// features that share services in a single executable.
//
// Start with [New] and no modules. An [App] implements [net/http.Handler],
// so it works with an existing server or [net/http/httptest.NewRecorder].
//
//	app := forest.New(nil)
//	app.Router().GET("/hello", func(c *forest.Ctx) error {
//		return c.OK("Hello, Forest!")
//	})
//
// Call [App.Listen] to run the server. When a feature needs its own routes,
// services or startup hooks, group them in a [Module]. Use [Module.Imports]
// and [Module.Exports] to share providers and [WithStrictModules] to check
// those boundaries.
//
// For a JSON endpoint register [HandleJSON] on [Router.POST]. It validates
// one complete body before invoking the callback. Attach [HeaderGuard] with
// [RouteBuilder.Guards] to verify credentials before decoding the body.
// Use [TenantSession] to check tenant membership in net/http handlers.
//
// Standard net/http handlers can read named route segments with
// r.PathValue("id"). Forest handlers can also use [Ctx.Param].
package forest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nuulabhq/goforest/version"
)

// Option configures a Forest App.
type Option func(*App)

// WithName sets the application name (used in logs, health check, and OpenAPI).
func WithName(name string) Option {
	return func(a *App) { a.name = name }
}

// WithVersion sets the application semantic version.
func WithVersion(ver string) Option {
	return func(a *App) { a.version = ver }
}

// WithLogger sets the structured slog.Logger used by the application and default middleware.
func WithLogger(l *slog.Logger) Option {
	return func(a *App) {
		if l != nil {
			a.logger = l
		}
	}
}

// WithGlobalPrefix prepends a base path (e.g. "/api/v1") to all module routes.
func WithGlobalPrefix(prefix string) Option {
	return func(a *App) { a.globalPrefix = prefix }
}

// WithOpenAPI enables automatic OpenAPI 3.1 JSON + interactive docs UI.
func WithOpenAPI(cfg OpenAPIConfig) Option {
	return func(a *App) {
		c := cfg
		if c.SpecPath == "" {
			c.SpecPath = "/openapi.json"
		}
		if c.DocsPath == "" {
			c.DocsPath = "/docs"
		}
		a.openAPICfg = &c
	}
}

// WithHealthCheck mounts GET /health and GET /ready endpoints automatically (default true).
func WithHealthCheck(enabled bool) Option {
	return func(a *App) { a.healthEnabled = enabled }
}

// WithReadTimeout sets the HTTP server read header timeout.
func WithReadTimeout(d time.Duration) Option {
	return func(a *App) { a.readTimeout = d }
}

// WithShutdownTimeout sets the maximum duration to wait for graceful shutdown.
func WithShutdownTimeout(d time.Duration) Option {
	return func(a *App) { a.shutdownTimeout = d }
}

// WithDebugErrors exposes internal 5xx error messages in JSON responses.
func WithDebugErrors(enabled bool) Option {
	return func(a *App) { a.debugErrors = enabled }
}

// WithViews registers a *ViewEngine for server-side html/template rendering via ctx.Render().
func WithViews(ve *ViewEngine) Option {
	return func(a *App) { a.views = ve }
}

// WithHealthChecks registers pluggable readiness HealthIndicators executed on GET /ready
// (NestJS @nestjs/terminus equivalent). Returns 503 if any indicator fails.
func WithHealthChecks(indicators ...HealthIndicator) Option {
	return func(a *App) { a.healthChecks = append(a.healthChecks, indicators...) }
}

// WithVersioning enables API versioning (URI /v1/, Header X-API-Version, Media-Type, or Custom).
func WithVersioning(cfg VersioningConfig) Option {
	return func(a *App) {
		c := cfg
		if c.Type == "" {
			c.Type = VersionURI
		}
		if c.Prefix == "" {
			c.Prefix = "v"
		}
		a.versioning = &c
	}
}

// App is the root Forest application kernel.
type App struct {
	name            string
	version         string
	logger          *slog.Logger
	globalPrefix    string
	openAPICfg      *OpenAPIConfig
	healthEnabled   bool
	healthChecks    []HealthIndicator
	views           *ViewEngine
	versioning      *VersioningConfig
	debugErrors     bool
	standalone      bool
	readTimeout     time.Duration
	shutdownTimeout time.Duration

	rootModules   []*Module
	strictModules bool
	orderedMods   []*Module
	moduleRefs    map[string]*ModuleRef
	lazyLoader    *LazyModuleLoader
	container     *Container
	tree          *routeTree
	pipeline      pipelineConfig
	httpEngine    HTTPEngine
	httpRun       *httpRun
	startedAt     time.Time

	mu             sync.Mutex
	initPhase      startupPhase
	bootstrapPhase startupPhase
	closed         bool
	shuttingDown   atomic.Bool
}

// New creates a new Forest App with the given root modules and options.
func New(rootModules []*Module, opts ...Option) *App {
	app := &App{
		name:            "forest-app",
		version:         version.String(),
		logger:          slog.Default(),
		healthEnabled:   true,
		readTimeout:     15 * time.Second,
		shutdownTimeout: 15 * time.Second,
		rootModules:     rootModules,
		moduleRefs:      make(map[string]*ModuleRef),
		container:       NewContainer(),
		tree:            newRouteTree(),
	}
	app.lazyLoader = &LazyModuleLoader{app: app}
	for _, opt := range opts {
		if opt != nil {
			opt(app)
		}
	}
	return app
}

// Container returns the application's root DI container.
func (a *App) Container() *Container { return a.container }

// Logger returns the application's structured logger.
func (a *App) Logger() *slog.Logger { return a.logger }

// Use registers global middleware that runs on every route.
func (a *App) Use(mw ...Middleware) *App {
	a.pipeline.middleware = append(a.pipeline.middleware, mw...)
	return a
}

// UseGuards registers global guards.
func (a *App) UseGuards(guards ...Guard) *App {
	a.pipeline.guards = append(a.pipeline.guards, guards...)
	return a
}

// UseInterceptors registers global interceptors.
func (a *App) UseInterceptors(interceptors ...Interceptor) *App {
	a.pipeline.interceptors = append(a.pipeline.interceptors, interceptors...)
	return a
}

// UsePipes registers global pipes.
func (a *App) UsePipes(pipes ...Pipe) *App {
	a.pipeline.pipes = append(a.pipeline.pipes, pipes...)
	return a
}

// UseFilters registers global exception filters.
func (a *App) UseFilters(filters ...ExceptionFilter) *App {
	a.pipeline.filters = append(a.pipeline.filters, filters...)
	return a
}

// Router returns a root router for direct route registration outside of modules.
func (a *App) Router() *Router {
	return &Router{
		tree:   a.tree,
		prefix: a.globalPrefix,
	}
}

// Routes returns metadata for all registered routes (for CLI inspection and docs).
func (a *App) Routes() []RouteInfo {
	out := make([]RouteInfo, 0, len(a.tree.routes))
	for _, e := range a.tree.routes {
		out = append(out, e.info)
	}
	return out
}

// Each phase mutates the app in place. Retrying after partial setup could
// register duplicate routes or run a hook twice. Callbacks can use App.Select,
// so the phase barrier must be independent of App.mu.
type startupPhase struct {
	once sync.Once
	err  error
}

func (p *startupPhase) run(ctx context.Context, start func(context.Context) error) error {
	p.once.Do(func() {
		if ctx == nil {
			ctx = context.Background()
		}
		// Once also completes on panic. Let the panic propagate to the
		// initiating caller, but never report success to subsequent callers.
		p.err = errors.New("forest: startup interrupted")
		p.err = start(ctx)
	})
	return p.err
}

// Init wires all modules, resolves DI dependencies, registers controller routes,
// compiles request pipelines, and runs OnModuleInit hooks. Concurrent callers
// wait for the first attempt and share its result. Build a new App after failure.
func (a *App) Init(ctx context.Context) error {
	return a.initPhase.run(ctx, a.initialize)
}

func (a *App) initialize(ctx context.Context) error {
	// Register built-in framework values into DI container (only if not already overridden).
	if !Has[*App](a.container) {
		a.container.Register(Value(a))
	}
	if !Has[*slog.Logger](a.container) {
		a.container.Register(Value(a.logger))
	}
	if a.views != nil && !Has[*ViewEngine](a.container) {
		a.container.Register(Value(a.views))
	}
	if !Has[*ModuleRef](a.container) {
		a.container.Register(Value(&ModuleRef{app: a, container: a.container}))
	}
	if !Has[*LazyModuleLoader](a.container) {
		a.container.Register(Value(a.lazyLoader))
	}

	// 1. Flatten modules in dependency order (imports before importers)
	ordered, err := flattenModules(a.rootModules)
	if err != nil {
		return err
	}
	// 2. Register all module providers (skipping any types overridden prior to Init)
	// and record per-module provider ownership for App.Select(name) strict lookups.
	a.mu.Lock()
	if a.strictModules {
		if err := validateModules(ordered); err != nil {
			a.mu.Unlock()
			return err
		}
	}
	a.orderedMods = ordered
	for _, mod := range ordered {
		a.registerModule(mod)
	}
	a.mu.Unlock()

	// 3. Eagerly validate & construct all singleton providers
	if err := a.container.ResolveAll(); err != nil {
		return fmt.Errorf("forest: DI initialization failed: %w", err)
	}

	if !a.standalone {
		// 4. Construct and mount all controllers from every module
		for _, mod := range ordered {
			modPrefix := mod.prefix
			if !mod.skipGlobalPrefix {
				modPrefix = joinPath(a.globalPrefix, mod.prefix)
			}
			for _, rawCtrl := range mod.controllers {
				ctrl, err := instantiateController(a.moduleContainer(mod), rawCtrl)
				if err != nil {
					return fmt.Errorf("forest: module %q controller init failed: %w", mod.name, err)
				}
				ctrlPrefix := modPrefix
				if pc, ok := ctrl.(PrefixedController); ok {
					ctrlPrefix = joinPath(ctrlPrefix, pc.Prefix())
				}
				router := &Router{
					tree:             a.tree,
					prefix:           ctrlPrefix,
					moduleName:       mod.name,
					tags:             nonEmptySlice(mod.name),
					skipGlobalPrefix: mod.skipGlobalPrefix,
					pipeline:         mod.pipeline.clone(),
				}
				ctrl.Routes(router)
			}
		}

		// 5. Built-in health & OpenAPI routes
		if a.healthEnabled {
			a.mountHealthRoutes()
		}
		if a.openAPICfg != nil {
			a.mountOpenAPIRoutes()
		}

		// 5b. Apply API versioning (URI / Header / MediaType / Custom + multi-version + VersionNeutral)
		if a.versioning != nil {
			if a.versioning.Type == VersionURI {
				expanded := make([]*routeEntry, 0, len(a.tree.routes))
				gp := strings.TrimRight(a.globalPrefix, "/")
				if gp != "" && !strings.HasPrefix(gp, "/") {
					gp = "/" + gp
				}
				for _, entry := range a.tree.routes {
					versions := effectiveVersions(entry.info)
					if len(versions) == 0 && a.versioning.DefaultVersion != "" && a.versioning.DefaultVersion != VersionNeutral && !entry.skipGlobalPrefix {
						versions = []string{a.versioning.DefaultVersion}
					}
					if len(versions) == 0 {
						expanded = append(expanded, entry)
						continue
					}
					for _, v := range versions {
						cp := *entry
						cp.info = entry.info
						cp.info.Version = v
						cp.info.Versions = []string{v}
						cp.groupPipeline = entry.groupPipeline.clone()
						cp.localPipeline = entry.localPipeline.clone()
						if v != VersionNeutral {
							vSeg := "/" + a.versioning.Prefix + v
							if gp != "" && !entry.skipGlobalPrefix && (cp.info.Path == gp || strings.HasPrefix(cp.info.Path, gp+"/")) {
								rest := strings.TrimPrefix(cp.info.Path, gp)
								cp.info.Path = joinPath(joinPath(gp, vSeg), rest)
							} else {
								cp.info.Path = joinPath(vSeg, cp.info.Path)
							}
						}
						expanded = append(expanded, &cp)
					}
				}
				a.tree.routes = expanded
			} else {
				for _, entry := range a.tree.routes {
					versions := effectiveVersions(entry.info)
					if len(versions) == 0 && a.versioning.DefaultVersion != "" && !entry.skipGlobalPrefix {
						entry.info.Version = a.versioning.DefaultVersion
						entry.info.Versions = []string{a.versioning.DefaultVersion}
					}
				}
			}
			a.tree.rebuild()
		}

		// 6. Compile pipelines for all registered routes
		basePipeline := a.pipeline.clone()
		basePipeline.filters = append([]ExceptionFilter{DefaultExceptionFilter{IncludeInternal: a.debugErrors}}, basePipeline.filters...)
		for _, entry := range a.tree.routes {
			merged := mergePipelines(basePipeline, entry.groupPipeline, entry.localPipeline)
			entry.info.GuardCount = len(merged.guards)
			entry.pipes = merged.pipes
			entry.compiled = composePipeline(merged, entry.handler)
			if a.strictModules {
				if ref, err := a.Select(entry.info.Module); err == nil {
					next := entry.compiled
					entry.compiled = func(ctx *Ctx) error {
						ctx.setParent(ref.container)
						return next(ctx)
					}
				}
			}
		}
	}

	// 7. Run OnModuleInit lifecycle hooks on instantiated providers & modules
	for _, inst := range a.container.Instances() {
		if hook, ok := inst.(OnModuleInit); ok {
			if err := hook.OnModuleInit(ctx); err != nil {
				return fmt.Errorf("forest: OnModuleInit failed for %T: %w", inst, err)
			}
		}
	}
	for _, mod := range ordered {
		for _, fn := range mod.onInit {
			if err := fn(ctx, a.moduleContainer(mod)); err != nil {
				return fmt.Errorf("forest: module %q OnInit failed: %w", mod.name, err)
			}
		}
	}

	a.mu.Lock()
	a.startedAt = time.Now()
	a.mu.Unlock()
	return nil
}

// Bootstrap runs OnAppBootstrap hooks once after Init and shares their result
// with concurrent callers. It is called automatically by Listen/Run.
func (a *App) Bootstrap(ctx context.Context) error {
	if err := a.Init(ctx); err != nil {
		return err
	}
	return a.bootstrapPhase.run(ctx, a.bootstrap)
}

func (a *App) bootstrap(ctx context.Context) error {
	a.mu.Lock()
	ordered := append([]*Module(nil), a.orderedMods...)
	a.mu.Unlock()
	for _, inst := range a.container.Instances() {
		if hook, ok := inst.(OnAppBootstrap); ok {
			if err := hook.OnAppBootstrap(ctx); err != nil {
				return fmt.Errorf("forest: OnAppBootstrap failed for %T: %w", inst, err)
			}
		}
	}
	for _, mod := range ordered {
		for _, fn := range mod.onBootstrap {
			if err := fn(ctx, a.moduleContainer(mod)); err != nil {
				return fmt.Errorf("forest: module %q OnBootstrap failed: %w", mod.name, err)
			}
		}
	}
	return nil
}

// Close runs BeforeShutdown, shuts down the HTTP server (if running), invokes
// OnModuleDestroy hooks in reverse dependency order, and finally invokes OnAppShutdown.
func (a *App) Close(ctx context.Context) error {
	return a.CloseWithSignal(ctx, "")
}

// CloseWithSignal performs graceful shutdown and propagates the termination
// signal name (e.g. "SIGTERM") to OnAppShutdown hooks.
func (a *App) CloseWithSignal(ctx context.Context, sig string) error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	a.shuttingDown.Store(true)
	run := a.httpRun
	ordered := append([]*Module(nil), a.orderedMods...)
	a.mu.Unlock()

	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), a.shutdownTimeout)
		defer cancel()
	}

	var firstErr error
	if run != nil {
		defer func() { run.done <- firstErr }()
	}
	recordErr := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	// 1. BeforeShutdown hooks
	for i := len(ordered) - 1; i >= 0; i-- {
		for _, fn := range ordered[i].onShutdown {
			recordErr(fn(ctx, a.moduleContainer(ordered[i])))
		}
	}
	instances := a.container.Instances()
	for i := len(instances) - 1; i >= 0; i-- {
		if hook, ok := instances[i].(BeforeShutdown); ok {
			recordErr(hook.BeforeShutdown(ctx))
		}
	}

	// 2. Gracefully drain HTTP server
	if run != nil && run.server != nil {
		if err := run.server.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
			recordErr(err)
		}
	}

	// 3. OnModuleDestroy hooks in reverse initialization order
	for i := len(ordered) - 1; i >= 0; i-- {
		for _, fn := range ordered[i].onDestroy {
			recordErr(fn(ctx, a.moduleContainer(ordered[i])))
		}
	}
	for i := len(instances) - 1; i >= 0; i-- {
		if hook, ok := instances[i].(OnModuleDestroy); ok {
			recordErr(hook.OnModuleDestroy(ctx))
		}
	}

	// 4. Final OnAppShutdown hooks after all connections are closed
	for i := len(ordered) - 1; i >= 0; i-- {
		for _, fn := range ordered[i].onAppShutdown {
			recordErr(fn(ctx, a.moduleContainer(ordered[i]), sig))
		}
	}
	for i := len(instances) - 1; i >= 0; i-- {
		if hook, ok := instances[i].(OnAppShutdown); ok {
			recordErr(hook.OnAppShutdown(ctx, sig))
		}
	}

	return firstErr
}

// Listen initializes, bootstraps, serves HTTP on addr, and shuts down gracefully
// on SIGINT or SIGTERM.
func (a *App) Listen(addr string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return a.ListenContext(ctx, addr)
}

// ListenContext bootstraps the app and serves HTTP on addr until ctx is
// canceled, Close is called, or the server exits. A bind failure leaves the
// app available for another address. After binding, ListenContext waits for
// shutdown hooks even when the engine fails to start.
func (a *App) ListenContext(ctx context.Context, addr string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if a.IsShuttingDown() {
		return http.ErrServerClosed
	}
	if err := a.Bootstrap(ctx); err != nil {
		return err
	}
	if addr == "" {
		addr = ":8080"
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("forest: failed to listen on %s: %w", addr, err)
	}
	defer ln.Close()
	return a.serveListener(ctx, ln)
}

func (a *App) serveListener(ctx context.Context, ln net.Listener) (err error) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return http.ErrServerClosed
	}
	if a.httpRun != nil {
		a.mu.Unlock()
		return errors.New("forest: HTTP listener already started")
	}
	run := &httpRun{done: make(chan error, 1)}
	a.httpRun = run
	a.mu.Unlock()
	defer func() {
		_ = a.Close(nil)
		// Close returns immediately if another caller is already draining.
		if shutdownErr := <-run.done; shutdownErr != nil {
			if err == nil {
				err = shutdownErr
			} else {
				err = errors.Join(err, shutdownErr)
			}
		}
	}()

	if ctx.Err() != nil {
		return nil
	}
	srv, err := a.newHTTPServer()
	if err != nil {
		return err
	}
	a.mu.Lock()
	if a.closed {
		// External Close finished or started while the engine was being created.
		a.mu.Unlock()
		cleanup, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
		defer cancel()
		return srv.Shutdown(cleanup)
	}
	run.server = srv
	a.mu.Unlock()

	a.logger.Info("forest server started",
		"app", a.name,
		"version", a.version,
		"addr", ln.Addr().String(),
		"routes", len(a.tree.routes),
	)
	stop := context.AfterFunc(ctx, func() {
		a.logger.Info("forest shutting down gracefully")
		_ = a.Close(nil)
	})
	defer stop()
	err = srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// ServeHTTP implements http.Handler.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.serve(w, newCtx(w, r, a.container))
}

func (a *App) serve(w http.ResponseWriter, ctx *Ctx) {
	// Initialization belongs to the app. A disconnected first client must
	// not cancel startup for every subsequent request.
	if err := a.Init(context.Background()); err != nil {
		message := "forest initialization error"
		if a.debugErrors {
			message += ": " + err.Error()
		}
		http.Error(w, message, http.StatusInternalServerError)
		return
	}

	reqVersion := extractRequestVersion(ctx, a.versioning)
	method, requestPath := ctx.Method(), ctx.Path()
	path := strings.Trim(requestPath, "/")
	entry, allowed := a.tree.match(method, path, reqVersion)
	if entry != nil {
		ctx.route = entry
		if len(entry.captures) > 0 {
			entry.bindPathValues(ctx, path)
		}
		_ = entry.compiled(ctx)
		return
	}

	// Run global middleware + exception filters for 405 / 404 (so CORS, RequestID, Logger apply!)
	notFoundHandler := func(c *Ctx) error {
		if len(allowed) > 0 {
			c.SetHeader("Allow", strings.Join(allowed, ", "))
			return MethodNotAllowed("method %s not allowed on %s", method, requestPath)
		}
		return NotFound("route %s %s not found", method, requestPath)
	}
	basePipeline := a.pipeline.clone()
	basePipeline.filters = append([]ExceptionFilter{DefaultExceptionFilter{IncludeInternal: a.debugErrors}}, basePipeline.filters...)
	_ = composePipeline(basePipeline, notFoundHandler)(ctx)
}

func instantiateController(container *Container, raw any) (Controller, error) {
	if ctrl, ok := raw.(Controller); ok {
		// Allow optional `inject:""` struct tag injection on pre-constructed controllers.
		if rv := reflect.ValueOf(raw); rv.Kind() == reflect.Pointer && !rv.IsNil() && rv.Elem().Kind() == reflect.Struct {
			if err := container.Populate(raw); err != nil {
				return nil, err
			}
		}
		return ctrl, nil
	}
	rv := reflect.ValueOf(raw)
	if !rv.IsValid() || rv.Kind() != reflect.Func {
		return nil, fmt.Errorf("controller %T must implement forest.Controller or be a constructor function", raw)
	}
	def := Provider(raw)
	inst, err := def.build(container, nil)
	if err != nil {
		return nil, err
	}
	ctrl, ok := inst.(Controller)
	if !ok {
		return nil, fmt.Errorf("controller constructor returned %T which does not implement forest.Controller", inst)
	}
	return ctrl, nil
}

func (a *App) mountHealthRoutes() {
	r := &Router{tree: a.tree, moduleName: "health", tags: []string{"Health"}, skipGlobalPrefix: true}
	r.GET("/health", func(c *Ctx) error {
		return c.OK(map[string]any{
			"status":         "ok",
			"app":            a.name,
			"version":        a.version,
			"uptime_seconds": int(time.Since(a.startedAt).Seconds()),
		})
	}).Version(VersionNeutral).Summary("Liveness health check")

	r.GET("/ready", func(c *Ctx) error {
		if a.IsShuttingDown() {
			return c.JSON(http.StatusServiceUnavailable, map[string]any{
				"status": "shutting_down",
			})
		}
		if len(a.healthChecks) == 0 {
			return c.OK(map[string]any{"status": "ready"})
		}
		ok, details := runHealthIndicators(c.Context(), a.healthChecks)
		status := http.StatusOK
		state := "ready"
		if !ok {
			status = http.StatusServiceUnavailable
			state = "degraded"
		}
		return c.JSON(status, map[string]any{
			"status": state,
			"checks": details,
		})
	}).Version(VersionNeutral).Summary("Readiness probe with health indicators")
}

func (a *App) mountOpenAPIRoutes() {
	cfg := a.openAPICfg
	r := &Router{tree: a.tree, moduleName: "openapi", tags: []string{"OpenAPI"}, skipGlobalPrefix: true}
	r.GET(cfg.SpecPath, func(c *Ctx) error {
		return c.OK(a.OpenAPISpec())
	}).Version(VersionNeutral).Summary("OpenAPI 3.1 JSON specification")

	title := cfg.Title
	if title == "" {
		title = a.name
	}
	html := openAPIDocsHTML(title, cfg.SpecPath)
	r.GET(cfg.DocsPath, func(c *Ctx) error {
		return c.HTML(http.StatusOK, html)
	}).Version(VersionNeutral).Summary("Interactive API documentation")
}

func nonEmptySlice(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}
