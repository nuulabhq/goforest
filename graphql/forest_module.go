package graphql

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/cache"
)

// Resolver is implemented by NestJS-style GraphQL resolver structs that register
// Queries, Mutations, and FieldResolvers onto the shared *graphql.Schema.
type Resolver interface {
	Register(s *Schema)
}

// ModuleOptions configures the Forest GraphQL Module.
type ModuleOptions struct {
	// Schema is an optional pre-built Schema. If nil, a new Schema is created.
	Schema *Schema
	// Path is the GraphQL HTTP endpoint (defaults to "/graphql").
	Path string
	// Playground serves the built-in interactive GraphQL Playground UI on browser GET requests (default true).
	Playground *bool
	// ExposeSDL mounts GET <Path>/sdl returning the generated GraphQL SDL (default true).
	ExposeSDL *bool
	// Resolvers registers NestJS-style Resolver instances or constructor functions
	// (auto-wired via Forest's DI container, just like Controllers!).
	Resolvers []any
	// Security configures depth, complexity, alias, introspection, and deprecation policies.
	Security *SecurityConfig
	// PersistedQueries enables Apollo APQ and/or strict Trusted Documents allow-list mode.
	PersistedQueries PersistedQueryConfig
	// CacheStore enables response caching for queries with WithCacheControl hints.
	// When nil, automatically resolves cache.Store from Forest DI if available.
	CacheStore cache.Store
	// UseHTTPStatusCodes returns real HTTP 4xx/5xx status codes when GraphQL
	// requests fail parsing, security validation, or authorization guards (instead of always 200 OK).
	UseHTTPStatusCodes bool
	// Plugins registers NestJS/Apollo lifecycle plugins (e.g. TimingPlugin{}).
	Plugins []Plugin
	// FieldMiddleware registers global NestJS-style field middleware.
	FieldMiddleware []FieldMiddleware
	// Federation enables Apollo Federation v2 Subgraph (_service & _entities).
	Federation bool
}

type gqlController struct {
	schema          *Schema
	path            string
	playground      bool
	exposeSDL       bool
	apq             *persistedQueryStore
	cacheStore      cache.Store
	useHTTPStatuses bool
}

func (c *gqlController) executeHTTP(ctx *forest.Ctx, req Request) error {
	// 1. Resolve APQ / Trusted Documents
	if apqErr := c.apq.resolve(&req); apqErr != nil {
		status := http.StatusOK
		if c.useHTTPStatuses {
			if st, ok := apqErr.Extensions["status"].(int); ok && st >= 400 {
				status = st
			}
		}
		return ctx.JSON(status, &Response{Errors: []*Error{apqErr}})
	}

	// 2. Check response cache for read queries (when CacheStore is configured)
	authSubject := ctx.BearerToken()
	var cacheKey string
	if c.cacheStore != nil && strings.TrimSpace(req.Query) != "" && !strings.HasPrefix(strings.TrimSpace(req.Query), "mutation") {
		scope := CachePublic
		if authSubject != "" {
			scope = CachePrivate
		}
		cacheKey = computeResponseCacheKey(req, scope, authSubject)
		if cached, ok := readCachedResponse(ctx.Context(), c.cacheStore, cacheKey); ok {
			etag := computeETag(cached)
			ctx.SetHeader("ETag", etag)
			ctx.SetHeader("X-GraphQL-Cache", "HIT")
			if ctx.Header("If-None-Match") == etag {
				return ctx.Status(http.StatusNotModified)
			}
			return ctx.Bytes(http.StatusOK, "application/json; charset=utf-8", cached)
		}
	}

	// 3. Execute GraphQL operation
	resp := c.schema.Execute(ctx, req)

	status := http.StatusOK
	if c.useHTTPStatuses && resp.HTTPStatus >= 400 {
		status = resp.HTTPStatus
	}

	// 4. Emit Cache-Control / ETag headers and populate response cache on cacheable queries
	if resp.OperationType == "query" && len(resp.Errors) == 0 && resp.CacheMaxAge > 0 {
		payload, err := json.Marshal(resp)
		if err == nil {
			etag := computeETag(payload)
			ctx.SetHeader("Cache-Control", formatCacheControlHeader(resp.CacheMaxAge, resp.CacheScope))
			ctx.SetHeader("ETag", etag)
			ctx.SetHeader("X-GraphQL-Cache", "MISS")
			if c.cacheStore != nil {
				key := computeResponseCacheKey(req, resp.CacheScope, authSubject)
				_ = c.cacheStore.Set(ctx.Context(), key, payload, resp.CacheMaxAge)
			}
			if ctx.Header("If-None-Match") == etag {
				return ctx.Status(http.StatusNotModified)
			}
			return ctx.Bytes(status, "application/json; charset=utf-8", payload)
		}
	}

	return ctx.JSON(status, resp)
}

func (c *gqlController) Routes(r *forest.Router) {
	p := c.path
	if p == "" {
		p = "/graphql"
	}

	r.POST(p, func(ctx *forest.Ctx) error {
		var req Request
		if err := json.NewDecoder(ctx.Request().Body).Decode(&req); err != nil {
			return forest.BadRequest("invalid GraphQL JSON payload: %v", err)
		}
		// Route subscription operations over graphql-sse when Accept: text/event-stream or query starts with subscription
		if strings.Contains(ctx.Header("Accept"), "text/event-stream") || strings.HasPrefix(strings.TrimSpace(req.Query), "subscription") {
			return c.serveGraphQLSSE(ctx, req)
		}
		return c.executeHTTP(ctx, req)
	}).Summary("Execute GraphQL query, mutation, or SSE subscription").Tags("GraphQL")

	r.GET(p, func(ctx *forest.Ctx) error {
		// Upgrade graphql-ws WebSocket connections seamlessly on /graphql
		if strings.EqualFold(ctx.Header("Upgrade"), "websocket") {
			return c.serveGraphQLWS(ctx)
		}
		q := ctx.Query("query")
		extRaw := ctx.Query("extensions")
		if q != "" || extRaw != "" {
			var vars map[string]any
			if rawVars := ctx.Query("variables"); rawVars != "" {
				if err := json.Unmarshal([]byte(rawVars), &vars); err != nil {
					return forest.BadRequest("invalid GraphQL variables JSON: %v", err)
				}
			}
			var ext map[string]any
			if extRaw != "" {
				if err := json.Unmarshal([]byte(extRaw), &ext); err != nil {
					return forest.BadRequest("invalid GraphQL extensions JSON: %v", err)
				}
			}
			req := Request{
				Query:         q,
				OperationName: ctx.Query("operationName"),
				Variables:     vars,
				Extensions:    ext,
			}
			if strings.Contains(ctx.Header("Accept"), "text/event-stream") || strings.HasPrefix(strings.TrimSpace(q), "subscription") {
				return c.serveGraphQLSSE(ctx, req)
			}
			return c.executeHTTP(ctx, req)
		}
		if c.playground && strings.Contains(ctx.Header("Accept"), "text/html") {
			return ctx.HTML(http.StatusOK, playgroundHTML(p))
		}
		return ctx.OK(map[string]any{
			"endpoint": p,
			"sdl":      p + "/sdl",
		})
	}).Summary("GraphQL Playground UI or GET query execution").Tags("GraphQL")

	if c.exposeSDL {
		r.GET(p+"/sdl", func(ctx *forest.Ctx) error {
			return ctx.Text(http.StatusOK, c.schema.SDL())
		}).Summary("GraphQL Schema Definition Language (SDL)").Tags("GraphQL")
	}
}

// Module creates a global Forest GraphQLModule providing *graphql.Schema,
// auto-wiring any Resolver constructors through Forest's DI container, and
// mounting POST/GET /graphql + /graphql/sdl + Playground UI.
func Module(opts ...ModuleOptions) *forest.Module {
	var opt ModuleOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	schema := opt.Schema
	if schema == nil {
		schema = NewSchema()
	}
	if opt.Security != nil {
		schema.SetSecurity(*opt.Security)
	}
	if len(opt.Plugins) > 0 {
		schema.UsePlugins(opt.Plugins...)
	}
	if len(opt.FieldMiddleware) > 0 {
		schema.UseFieldMiddleware(opt.FieldMiddleware...)
	}
	if opt.Federation {
		schema.EnableFederation()
	}
	path := opt.Path
	if path == "" {
		path = "/graphql"
	}
	playground := true
	if opt.Playground != nil {
		playground = *opt.Playground
	}
	exposeSDL := true
	if opt.ExposeSDL != nil {
		exposeSDL = *opt.ExposeSDL
	}

	ctrl := &gqlController{
		schema:          schema,
		path:            path,
		playground:      playground,
		exposeSDL:       exposeSDL,
		apq:             newPersistedQueryStore(opt.PersistedQueries),
		cacheStore:      opt.CacheStore,
		useHTTPStatuses: opt.UseHTTPStatusCodes,
	}

	return forest.NewModule("graphql").
		Global().
		SkipGlobalPrefix().
		Providers(forest.Value(schema)).
		Controllers(ctrl).
		OnInit(func(_ context.Context, c *forest.Container) error {
			if ctrl.cacheStore == nil {
				if st, err := forest.Resolve[cache.Store](c); err == nil && st != nil {
					ctrl.cacheStore = st
				}
			}
			for _, raw := range opt.Resolvers {
				res, err := instantiateResolver(c, raw)
				if err != nil {
					return err
				}
				res.Register(schema)
			}
			return nil
		})
}

func instantiateResolver(c *forest.Container, raw any) (Resolver, error) {
	if r, ok := raw.(Resolver); ok {
		return r, nil
	}
	rv := reflect.ValueOf(raw)
	if !rv.IsValid() || rv.Kind() != reflect.Func {
		return nil, fmt.Errorf("graphql: resolver %T must implement graphql.Resolver or be a constructor", raw)
	}
	// Resolve via a temporary child container using Forest's constructor DI
	child := c.Child()
	def := forest.Provider(raw)
	child.Register(def)
	// Invoke constructor through Resolve on its return type
	ft := rv.Type()
	args := make([]reflect.Value, ft.NumIn())
	for i := 0; i < ft.NumIn(); i++ {
		paramT := ft.In(i)
		if paramT == reflect.TypeOf((*forest.Container)(nil)) {
			args[i] = reflect.ValueOf(c)
			continue
		}
		if paramT == reflect.TypeOf((*Schema)(nil)) {
			s, err := forest.Resolve[*Schema](c)
			if err != nil {
				return nil, err
			}
			args[i] = reflect.ValueOf(s)
			continue
		}
		// Resolve arbitrary dependency from parent container via a helper struct
		val, err := resolveDynamic(c, paramT)
		if err != nil {
			return nil, fmt.Errorf("graphql: wiring resolver %v arg %d (%v): %w", ft, i, paramT, err)
		}
		args[i] = val
	}
	outs := rv.Call(args)
	if len(outs) == 2 && !outs[1].IsNil() {
		return nil, outs[1].Interface().(error)
	}
	res, ok := outs[0].Interface().(Resolver)
	if !ok {
		return nil, fmt.Errorf("graphql: resolver constructor returned %T which does not implement graphql.Resolver", outs[0].Interface())
	}
	return res, nil
}

func resolveDynamic(c *forest.Container, target reflect.Type) (reflect.Value, error) {
	// Use Container.Populate on a dynamically constructed 1-field struct with `inject:""`
	st := reflect.StructOf([]reflect.StructField{{
		Name: "Dep",
		Type: target,
		Tag:  `inject:""`,
	}})
	holder := reflect.New(st)
	if err := c.Populate(holder.Interface()); err != nil {
		return reflect.Value{}, err
	}
	return holder.Elem().Field(0), nil
}

func playgroundHTML(endpoint string) string {
	return fmt.Sprintf(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>Forest GraphQL Playground</title>
  <style>
    :root { --bg:#0f1b17; --panel:#162621; --border:#243d35; --text:#ecfdf5; --muted:#94a3b8; --accent:#10b981; }
    * { box-sizing: border-box; }
    body { margin:0; font-family: ui-sans-serif, system-ui, sans-serif; background:var(--bg); color:var(--text); height:100vh; display:flex; flex-direction:column; }
    header { padding:14px 24px; border-bottom:1px solid var(--border); display:flex; align-items:center; justify-content:space-between; }
    header h1 { margin:0; font-size:16px; }
    header .actions { display:flex; gap:10px; align-items:center; }
    button { background:var(--accent); color:#052e16; border:none; border-radius:6px; padding:8px 16px; font-weight:700; cursor:pointer; }
    a { color:var(--accent); text-decoration:none; font-size:13px; }
    .grid { flex:1; display:grid; grid-template-columns:1fr 1fr; gap:1px; background:var(--border); min-height:0; }
    .pane { background:var(--bg); display:flex; flex-direction:column; min-height:0; }
    .label { padding:8px 14px; font-size:11px; letter-spacing:0.06em; text-transform:uppercase; color:var(--muted); border-bottom:1px solid var(--border); background:var(--panel); }
    textarea, pre { flex:1; margin:0; padding:14px; background:var(--bg); color:var(--text); border:none; outline:none; font-family:ui-monospace, monospace; font-size:13px; line-height:1.5; resize:none; overflow:auto; }
    .vars { height:130px; border-top:1px solid var(--border); display:flex; flex-direction:column; }
  </style>
</head>
<body>
  <header>
    <h1>🌲 Forest GraphQL Playground</h1>
    <div class="actions">
      <a href="%s/sdl" target="_blank">View SDL</a>
      <button id="run">▶ Run (⌘/Ctrl + Enter)</button>
    </div>
  </header>
  <div class="grid">
    <div class="pane">
      <div class="label">Query / Mutation</div>
      <textarea id="q">{ __schema { queryType { name } types { name kind } } }</textarea>
      <div class="vars">
        <div class="label">Variables (JSON)</div>
        <textarea id="vars">{}</textarea>
      </div>
    </div>
    <div class="pane">
      <div class="label">Response</div>
      <pre id="out">Click Run to execute query...</pre>
    </div>
  </div>
  <script>
    const run = async () => {
      const out = document.getElementById('out');
      out.textContent = 'Running...';
      try {
        const variables = JSON.parse(document.getElementById('vars').value || '{}');
        const res = await fetch(%q, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ query: document.getElementById('q').value, variables })
        });
        out.textContent = JSON.stringify(await res.json(), null, 2);
      } catch (err) {
        out.textContent = String(err);
      }
    };
    document.getElementById('run').onclick = run;
    document.addEventListener('keydown', e => { if ((e.metaKey || e.ctrlKey) && e.key === 'Enter') run(); });
  </script>
</body>
</html>`, endpoint, endpoint)
}
