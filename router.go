package forest

import (
	"net/http"
	"reflect"
	"sort"
	"strings"
)

// RouteInfo describes a registered route for introspection, CLI tables, and OpenAPI.
type RouteInfo struct {
	Method      string
	Path        string
	Version     string
	Versions    []string
	Module      string
	Summary     string
	Description string
	Tags        []string
	Security    []string
	Responses   map[int]string
	Deprecated  bool
	ReqType     reflect.Type
	ResType     reflect.Type
	GuardCount  int
}

// RouteBuilder allows fluent configuration on a single registered route
// (guards, interceptors, middleware, pipes, filters, and OpenAPI metadata).
type RouteBuilder struct {
	entry *routeEntry
}

// Use attaches route-specific middleware.
func (rb *RouteBuilder) Use(mw ...Middleware) *RouteBuilder {
	rb.entry.localPipeline.middleware = append(rb.entry.localPipeline.middleware, mw...)
	return rb
}

// Guards attaches route-specific guards.
func (rb *RouteBuilder) Guards(g ...Guard) *RouteBuilder {
	rb.entry.localPipeline.guards = append(rb.entry.localPipeline.guards, g...)
	return rb
}

// Interceptors attaches route-specific interceptors.
func (rb *RouteBuilder) Interceptors(i ...Interceptor) *RouteBuilder {
	rb.entry.localPipeline.interceptors = append(rb.entry.localPipeline.interceptors, i...)
	return rb
}

// Pipes attaches route-specific pipes.
func (rb *RouteBuilder) Pipes(p ...Pipe) *RouteBuilder {
	rb.entry.localPipeline.pipes = append(rb.entry.localPipeline.pipes, p...)
	return rb
}

// Filters attaches route-specific exception filters.
func (rb *RouteBuilder) Filters(f ...ExceptionFilter) *RouteBuilder {
	rb.entry.localPipeline.filters = append(rb.entry.localPipeline.filters, f...)
	return rb
}

// Summary sets the OpenAPI summary for this route.
func (rb *RouteBuilder) Summary(s string) *RouteBuilder {
	rb.entry.info.Summary = s
	return rb
}

// Description sets the OpenAPI description for this route.
func (rb *RouteBuilder) Description(d string) *RouteBuilder {
	rb.entry.info.Description = d
	return rb
}

// Tags sets OpenAPI tags for this route.
func (rb *RouteBuilder) Tags(tags ...string) *RouteBuilder {
	rb.entry.info.Tags = append(rb.entry.info.Tags, tags...)
	return rb
}

// Version tags this route with an API version (or VersionNeutral) used with WithVersioning.
func (rb *RouteBuilder) Version(v string) *RouteBuilder {
	return rb.Versions(v)
}

// Versions tags this route with one or more API versions (e.g. .Versions("1", "2") or VersionNeutral).
func (rb *RouteBuilder) Versions(versions ...string) *RouteBuilder {
	cleaned := make([]string, 0, len(versions))
	for _, v := range versions {
		v = strings.TrimSpace(v)
		if v != "" {
			cleaned = append(cleaned, v)
		}
	}
	rb.entry.info.Versions = cleaned
	if len(cleaned) > 0 {
		rb.entry.info.Version = cleaned[0]
	} else {
		rb.entry.info.Version = ""
	}
	return rb
}

// Security sets explicit OpenAPI security scheme names for this route (e.g. "bearerAuth", "apiKeyAuth").
func (rb *RouteBuilder) Security(schemes ...string) *RouteBuilder {
	rb.entry.info.Security = append(rb.entry.info.Security, schemes...)
	return rb
}

// Response documents an additional HTTP response status and description in OpenAPI.
func (rb *RouteBuilder) Response(status int, description string) *RouteBuilder {
	if rb.entry.info.Responses == nil {
		rb.entry.info.Responses = make(map[int]string)
	}
	rb.entry.info.Responses[status] = description
	return rb
}

// Deprecated marks this route as deprecated in OpenAPI.
func (rb *RouteBuilder) Deprecated() *RouteBuilder {
	rb.entry.info.Deprecated = true
	return rb
}

type routeEntry struct {
	strictJSON       bool
	info             RouteInfo
	captures         []pathCapture
	handler          HandlerFunc
	groupPipeline    pipelineConfig
	localPipeline    pipelineConfig
	compiled         HandlerFunc
	pipes            []Pipe
	skipGlobalPrefix bool
}

// The trie shares nodes between methods, versions and route prefixes.
// Parameter names belong to the selected route, not the first registration.
type pathCapture struct {
	name     string
	skip     int // bytes of static path preceding this capture
	wildcard bool
}

// Bind only the captures of the winning method and version. Read the
// wildcard directly from the path so a long suffix needs no split or join.
func (e *routeEntry) bindPathValues(c *Ctx, path string) {
	if n := len(e.captures); n > 1 {
		more := &extraParams{}
		if more.values = more.inline[:]; n-1 > len(more.inline) {
			more.values = make([]string, n-1)
		}
		c.moreParams = more
	}
	for i, p := range e.captures {
		// A wildcard can also match the prefix with no trailing slash.
		path = path[min(p.skip, len(path)):]
		value := path
		if !p.wildcard {
			value, path, _ = strings.Cut(path, "/")
		}
		if i == 0 {
			c.firstParam = value
		} else {
			c.moreParams.values[i-1] = value
		}
	}
	// A direct request receives its values in Ctx.Request.
	if r := c.req.Load(); r != nil {
		e.eachPathValue(c, r.SetPathValue)
	}
}

func (e *routeEntry) eachPathValue(c *Ctx, set func(name, value string)) {
	for i, p := range e.captures {
		if i == 0 {
			set(p.name, c.firstParam)
		} else {
			set(p.name, c.moreParams.values[i-1])
		}
	}
}

// routeNode is a segment trie node for fast HTTP path dispatch.
type routeNode struct {
	staticChildren map[string]*routeNode
	paramChild     *routeNode
	wildcardChild  *routeNode
	handlers       map[string][]*routeEntry // HTTP method -> versioned routeEntries
}

func newRouteNode() *routeNode {
	return &routeNode{
		staticChildren: make(map[string]*routeNode),
	}
}

type routeTree struct {
	root   *routeNode
	routes []*routeEntry
}

func newRouteTree() *routeTree {
	return &routeTree{root: newRouteNode()}
}

func (t *routeTree) add(entry *routeEntry) {
	t.routes = append(t.routes, entry)
	t.indexEntry(entry)
}

func (t *routeTree) rebuild() {
	t.root = newRouteNode()
	for _, e := range t.routes {
		t.indexEntry(e)
	}
}

func (t *routeTree) indexEntry(entry *routeEntry) {
	segs := splitPath(entry.info.Path)
	cur := t.root
	// Versioned entries may be shallow copies with different prefixes.
	// Each must own its offsets when the tree is rebuilt.
	entry.captures = nil
	skip := 0
	for _, seg := range segs {
		if strings.HasPrefix(seg, "*") {
			name := strings.TrimPrefix(seg, "*")
			if name == "" {
				name = "filepath"
			}
			if cur.wildcardChild == nil {
				cur.wildcardChild = newRouteNode()
			}
			entry.captures = append(entry.captures, pathCapture{name: name, skip: skip, wildcard: true})
			cur = cur.wildcardChild
			break
		}
		if name, ok := parseParamSegment(seg); ok {
			if cur.paramChild == nil {
				cur.paramChild = newRouteNode()
			}
			entry.captures = append(entry.captures, pathCapture{name: name, skip: skip})
			cur = cur.paramChild
			skip = 0
			continue
		}
		skip += len(seg) + 1
		next, ok := cur.staticChildren[seg]
		if !ok {
			next = newRouteNode()
			cur.staticChildren[seg] = next
		}
		cur = next
	}
	if cur.handlers == nil {
		cur.handlers = make(map[string][]*routeEntry)
	}
	// Replace entry with identical version signature or append new versioned entry
	list := cur.handlers[entry.info.Method]
	replaced := false
	sig := versionSignature(entry.info)
	for i, existing := range list {
		if versionSignature(existing.info) == sig {
			list[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, entry)
	}
	cur.handlers[entry.info.Method] = list
}

func versionSignature(info RouteInfo) string {
	if len(info.Versions) > 0 {
		return strings.Join(info.Versions, ",")
	}
	return info.Version
}

func (t *routeTree) match(method, path, reqVersion string) (*routeEntry, []string) {
	node := t.root.matchNode(path)
	if node == nil || len(node.handlers) == 0 {
		return nil, nil
	}
	if list, ok := node.handlers[method]; ok {
		if entry := selectVersionEntry(list, reqVersion); entry != nil {
			return entry, nil
		}
	}
	// HEAD falls back to GET if registered
	if method == http.MethodHead {
		if list, ok := node.handlers[http.MethodGet]; ok {
			if entry := selectVersionEntry(list, reqVersion); entry != nil {
				return entry, nil
			}
		}
	}
	allowed := make([]string, 0, len(node.handlers))
	for m := range node.handlers {
		allowed = append(allowed, m)
	}
	sort.Strings(allowed)
	return nil, allowed
}

func selectVersionEntry(list []*routeEntry, reqVersion string) *routeEntry {
	if reqVersion == "" && len(list) == 1 {
		return list[0]
	}
	var unversioned *routeEntry
	var neutral *routeEntry
	for _, e := range list {
		versions := effectiveVersions(e.info)
		if len(versions) == 0 {
			unversioned = e
			continue
		}
		for _, v := range versions {
			if v == VersionNeutral {
				neutral = e
			}
			if reqVersion != "" && v == reqVersion {
				return e
			}
		}
	}
	if neutral != nil {
		return neutral
	}
	return unversioned
}

func effectiveVersions(info RouteInfo) []string {
	if len(info.Versions) > 0 {
		return info.Versions
	}
	if info.Version != "" {
		return []string{info.Version}
	}
	return nil
}

func (cur *routeNode) matchNode(path string) *routeNode {
	if path == "" {
		if len(cur.handlers) > 0 {
			return cur
		}
		if cur.wildcardChild != nil && len(cur.wildcardChild.handlers) > 0 {
			return cur.wildcardChild
		}
		return nil
	}
	seg, rest, _ := strings.Cut(path, "/")

	// 1. Static match (highest precedence)
	if next, ok := cur.staticChildren[seg]; ok {
		if matched := next.matchNode(rest); matched != nil {
			return matched
		}
	}
	// 2. Parameter match (:id or {id})
	if cur.paramChild != nil {
		if matched := cur.paramChild.matchNode(rest); matched != nil {
			return matched
		}
	}
	// 3. Wildcard match (*filepath)
	if cur.wildcardChild != nil {
		return cur.wildcardChild
	}
	return nil
}

func parseParamSegment(seg string) (string, bool) {
	if strings.HasPrefix(seg, ":") && len(seg) > 1 {
		return seg[1:], true
	}
	if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") && len(seg) > 2 {
		return seg[1 : len(seg)-1], true
	}
	return "", false
}

func splitPath(p string) []string {
	p = strings.Trim(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

func joinPath(base, sub string) string {
	b := strings.TrimRight(base, "/")
	s := strings.TrimLeft(sub, "/")
	if b == "" && s == "" {
		return "/"
	}
	if b == "" {
		return "/" + s
	}
	if s == "" {
		return b
	}
	return b + "/" + s
}

// RouteHandler is satisfied by either a plain HandlerFunc or a typed generic
// handler produced by Handle[Req, Res], HandleNoBody[Res], or HandleVoid[Req].
type RouteHandler interface {
	toHandlerFunc() HandlerFunc
	reqType() reflect.Type
	resType() reflect.Type
}

// Handler adapts a plain HandlerFunc to RouteHandler.
type plainRouteHandler struct {
	fn HandlerFunc
}

func (p plainRouteHandler) toHandlerFunc() HandlerFunc { return p.fn }
func (p plainRouteHandler) reqType() reflect.Type      { return nil }
func (p plainRouteHandler) resType() reflect.Type      { return nil }

// Router registers HTTP routes with prefixes, groups, and pipeline layers.
// Use [HandleJSON] for a validated body and [RouteBuilder.Guards] for
// checks before decoding. A standard net/http handler can read :id or {id}
// with r.PathValue("id"). See [HeaderGuard] and [TenantSession].
type Router struct {
	tree             *routeTree
	prefix           string
	moduleName       string
	tags             []string
	versions         []string
	skipGlobalPrefix bool
	pipeline         pipelineConfig
}

// Group creates a sub-router sharing a path prefix and inheriting the parent's
// middleware, guards, interceptors, pipes, filters, versions, and OpenAPI tags.
func (r *Router) Group(prefix string, mw ...Middleware) *Router {
	p := r.pipeline.clone()
	p.middleware = append(p.middleware, mw...)
	return &Router{
		tree:             r.tree,
		prefix:           joinPath(r.prefix, prefix),
		moduleName:       r.moduleName,
		tags:             append([]string(nil), r.tags...),
		versions:         append([]string(nil), r.versions...),
		skipGlobalPrefix: r.skipGlobalPrefix,
		pipeline:         p,
	}
}

// Version sets default API version(s) on this router/group (inherited by sub-groups and routes).
func (r *Router) Version(versions ...string) *Router {
	cleaned := make([]string, 0, len(versions))
	for _, v := range versions {
		v = strings.TrimSpace(v)
		if v != "" {
			cleaned = append(cleaned, v)
		}
	}
	r.versions = cleaned
	return r
}

// Use adds middleware to this router/group.
func (r *Router) Use(mw ...Middleware) *Router {
	r.pipeline.middleware = append(r.pipeline.middleware, mw...)
	return r
}

// Guards adds guards to this router/group.
func (r *Router) Guards(g ...Guard) *Router {
	r.pipeline.guards = append(r.pipeline.guards, g...)
	return r
}

// Interceptors adds interceptors to this router/group.
func (r *Router) Interceptors(i ...Interceptor) *Router {
	r.pipeline.interceptors = append(r.pipeline.interceptors, i...)
	return r
}

// Pipes adds pipes to this router/group.
func (r *Router) Pipes(p ...Pipe) *Router {
	r.pipeline.pipes = append(r.pipeline.pipes, p...)
	return r
}

// Filters adds exception filters to this router/group.
func (r *Router) Filters(f ...ExceptionFilter) *Router {
	r.pipeline.filters = append(r.pipeline.filters, f...)
	return r
}

// Tags attaches default OpenAPI tags to all routes registered on this router/group.
func (r *Router) Tags(tags ...string) *Router {
	r.tags = append(r.tags, tags...)
	return r
}

// Add registers a route for any HTTP method. handler may be a forest.HandlerFunc,
// func(*forest.Ctx) error, a typed RouteHandler such as [HandleJSON],
// or a standard http.Handler / http.HandlerFunc. Use r.PathValue("id") for
// :id and {id} segments in net/http handlers.
func (r *Router) Add(method, path string, handler any) *RouteBuilder {
	fullPath := joinPath(r.prefix, path)
	var rh RouteHandler
	switch h := handler.(type) {
	case RouteHandler:
		rh = h
	case HandlerFunc:
		rh = plainRouteHandler{fn: h}
	case func(*Ctx) error:
		rh = plainRouteHandler{fn: h}
	case func(http.ResponseWriter, *http.Request):
		rh = plainRouteHandler{fn: func(c *Ctx) error {
			h(c.Response(), c.Request())
			return nil
		}}
	case http.Handler:
		rh = plainRouteHandler{fn: func(c *Ctx) error {
			h.ServeHTTP(c.Response(), c.Request())
			return nil
		}}
	default:
		panic("forest: unsupported route handler type")
	}

	var defaultVer string
	if len(r.versions) > 0 {
		defaultVer = r.versions[0]
	}
	entry := &routeEntry{
		info: RouteInfo{
			Method:   strings.ToUpper(method),
			Path:     fullPath,
			Version:  defaultVer,
			Versions: append([]string(nil), r.versions...),
			Module:   r.moduleName,
			Tags:     append([]string(nil), r.tags...),
			ReqType:  rh.reqType(),
			ResType:  rh.resType(),
		},
		handler:          rh.toHandlerFunc(),
		groupPipeline:    r.pipeline.clone(),
		skipGlobalPrefix: r.skipGlobalPrefix,
	}
	_, entry.strictJSON = rh.(strictJSONRoute)
	r.tree.add(entry)
	builder := &RouteBuilder{entry: entry}
	if entry.strictJSON {
		builder.Response(400, "Invalid JSON or validation failure").Response(413, "Request body too large")
	}
	return builder
}

func (r *Router) GET(path string, handler any) *RouteBuilder {
	return r.Add(http.MethodGet, path, handler)
}

// POST registers a POST route. Wrap a typed handler with [HandleJSON] to
// require one non-null JSON value, validate it and return 201 on success.
func (r *Router) POST(path string, handler any) *RouteBuilder {
	return r.Add(http.MethodPost, path, handler)
}

func (r *Router) PUT(path string, handler any) *RouteBuilder {
	return r.Add(http.MethodPut, path, handler)
}

func (r *Router) PATCH(path string, handler any) *RouteBuilder {
	return r.Add(http.MethodPatch, path, handler)
}

func (r *Router) DELETE(path string, handler any) *RouteBuilder {
	return r.Add(http.MethodDelete, path, handler)
}

func (r *Router) OPTIONS(path string, handler any) *RouteBuilder {
	return r.Add(http.MethodOptions, path, handler)
}

func (r *Router) HEAD(path string, handler any) *RouteBuilder {
	return r.Add(http.MethodHead, path, handler)
}
