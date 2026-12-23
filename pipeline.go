package forest

// HandlerFunc is the core Forest request handler signature.
// Returning an error automatically invokes the active ExceptionFilter chain.
type HandlerFunc func(ctx *Ctx) error

// Middleware wraps a HandlerFunc, running before and/or after the downstream pipeline.
type Middleware func(next HandlerFunc) HandlerFunc

// Guard determines whether a request is allowed to proceed (auth, RBAC, scopes, feature flags).
// Returning (false, nil) responds with 403 Forbidden.
// Returning (false, err) passes err to the ExceptionFilter (e.g. Unauthorized).
type Guard interface {
	CanActivate(ctx *Ctx) (bool, error)
}

// GuardFunc adapts a function to Guard.
type GuardFunc func(ctx *Ctx) (bool, error)

func (f GuardFunc) CanActivate(ctx *Ctx) (bool, error) { return f(ctx) }

// Interceptor wraps handler execution (NestJS-style before/after hooks: logging,
// tracing, metrics, response shaping, caching, timeouts).
type Interceptor interface {
	Intercept(ctx *Ctx, next HandlerFunc) error
}

// InterceptorFunc adapts a function to Interceptor.
type InterceptorFunc func(ctx *Ctx, next HandlerFunc) error

func (f InterceptorFunc) Intercept(ctx *Ctx, next HandlerFunc) error { return f(ctx, next) }

// Pipe transforms or validates a bound request DTO before it reaches a typed handler.
type Pipe interface {
	Transform(ctx *Ctx, value any) (any, error)
}

// PipeFunc adapts a function to Pipe.
type PipeFunc func(ctx *Ctx, value any) (any, error)

func (f PipeFunc) Transform(ctx *Ctx, value any) (any, error) { return f(ctx, value) }

// pipelineConfig holds the ordered middleware, guards, interceptors, pipes, and filters
// attached to an app, module, route group, or individual route.
type pipelineConfig struct {
	middleware   []Middleware
	guards       []Guard
	interceptors []Interceptor
	pipes        []Pipe
	filters      []ExceptionFilter
}

func (p pipelineConfig) clone() pipelineConfig {
	return pipelineConfig{
		middleware:   append([]Middleware(nil), p.middleware...),
		guards:       append([]Guard(nil), p.guards...),
		interceptors: append([]Interceptor(nil), p.interceptors...),
		pipes:        append([]Pipe(nil), p.pipes...),
		filters:      append([]ExceptionFilter(nil), p.filters...),
	}
}

func mergePipelines(layers ...pipelineConfig) pipelineConfig {
	var out pipelineConfig
	for _, l := range layers {
		out.middleware = append(out.middleware, l.middleware...)
		out.guards = append(out.guards, l.guards...)
		out.interceptors = append(out.interceptors, l.interceptors...)
		out.pipes = append(out.pipes, l.pipes...)
		out.filters = append(out.filters, l.filters...)
	}
	return out
}

// composePipeline builds the full NestJS-style request lifecycle chain:
// Middleware -> Guards -> Interceptors -> Handler -> ExceptionFilters.
func composePipeline(cfg pipelineConfig, handler HandlerFunc) HandlerFunc {
	// Innermost: handler
	h := handler

	// Wrap with Interceptors (first registered wraps outermost)
	for i := len(cfg.interceptors) - 1; i >= 0; i-- {
		inter := cfg.interceptors[i]
		next := h
		h = func(ctx *Ctx) error {
			return inter.Intercept(ctx, next)
		}
	}

	// Wrap with Guards (run before interceptors & handler)
	if len(cfg.guards) > 0 {
		guards := cfg.guards
		next := h
		h = func(ctx *Ctx) error {
			for _, g := range guards {
				ok, err := g.CanActivate(ctx)
				if err != nil {
					return err
				}
				if !ok {
					return Forbidden("forbidden")
				}
			}
			return next(ctx)
		}
	}

	// Wrap with Middleware (outermost layer)
	for i := len(cfg.middleware) - 1; i >= 0; i-- {
		mw := cfg.middleware[i]
		h = mw(h)
	}

	// Wrap with ExceptionFilters (most specific filter runs first: reverse order)
	filters := cfg.filters
	return func(ctx *Ctx) error {
		err := h(ctx)
		if err == nil {
			return nil
		}
		for i := len(filters) - 1; i >= 0; i-- {
			if filters[i].Catch(ctx, err) {
				return nil
			}
		}
		// Fallback to default JSON filter
		DefaultExceptionFilter{}.Catch(ctx, err)
		return nil
	}
}
