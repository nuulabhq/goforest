package trace

import (
	"context"

	"github.com/nuulabhq/goforest"
)

// Interceptor returns a Forest Interceptor that starts an HTTP span for every
// request, propagates W3C traceparent headers, and sets X-Trace-ID on responses.
func Interceptor() forest.Interceptor {
	return forest.InterceptorFunc(func(ctx *forest.Ctx, next forest.HandlerFunc) error {
		reqCtx := ctx.Context()
		var opts []Option
		if tp := ctx.Header("traceparent"); tp != "" {
			if tid, sid, ok := ParseTraceParent(tp); ok {
				opts = append(opts, WithParent(tid, sid))
			}
		}
		name := ctx.Method() + " " + ctx.RoutePath()
		if ctx.RoutePath() == "" {
			name = ctx.Method() + " " + ctx.Path()
		}
		reqCtx, sp := Start(reqCtx, KindHTTP, name, opts...)
		sp.SetAttr("http.method", ctx.Method())
		sp.SetAttr("http.path", ctx.Path())
		if reqID := ctx.RequestID(); reqID != "" {
			sp.SetAttr("http.request_id", reqID)
		}
		ctx.WithContext(reqCtx)
		if sp != nil && sp.TraceID != "" {
			ctx.SetHeader("X-Trace-ID", sp.TraceID)
		}

		err := next(ctx)
		sp.SetAttr("http.status_code", ctx.StatusCode())
		if err != nil {
			sp.End(err)
		} else {
			sp.End(nil)
		}
		return err
	})
}

type traceController struct {
	store *MemoryStore
}

func (c *traceController) Routes(r *forest.Router) {
	h := Handler(c.store)
	r.GET(HandlerPrefix, h).Summary("List recorded traces").Tags("Tracing")
	r.GET(HandlerPrefix+"/*path", h).Summary("Query traces, spans, or SSE stream").Tags("Tracing")
}

// ModuleOptions configures the Forest TraceModule.
type ModuleOptions struct {
	Store     *MemoryStore
	MountAPI  bool
	SetGlobal bool
}

// Module creates a global Forest TraceModule providing *trace.MemoryStore,
// installing the recorder, and optionally mounting /api/traces.
func Module(opts ...ModuleOptions) *forest.Module {
	var opt ModuleOptions
	if len(opts) > 0 {
		opt = opts[0]
	} else {
		opt = ModuleOptions{MountAPI: true, SetGlobal: true}
	}
	store := opt.Store
	if store == nil {
		store = NewMemoryStore(1000)
	}
	mod := forest.NewModule("trace").
		Global().
		SkipGlobalPrefix().
		Providers(forest.Value(store)).
		OnInit(func(_ context.Context, _ *forest.Container) error {
			if opt.SetGlobal {
				SetRecorder(store)
			}
			return nil
		})
	if opt.MountAPI {
		mod.Controllers(&traceController{store: store})
	}
	return mod
}
