package forest

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"sort"
	"strings"
)

// RouteInfo describes a registered route for introspection, CLI tables, and OpenAPI.
type RouteInfo struct {
	Buffered    bool // Declared safe for buffered HTTP/1.1 by RouteBuilder.Buffered.
	Name        string
	Method      string
	Path        string
	Pattern     string
	Constraints map[string]string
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
// (names, path constraints, match predicates, guards, interceptors, middleware,
// pipes, filters, and OpenAPI metadata).
type RouteBuilder struct {
	entry      *routeEntry
	tree       *routeTree
	namePrefix string
}

// Name assigns a unique route name (prefixed by any group [Router.NamePrefix])
// for reverse URL generation via [App.URL], [App.URLFor], [Ctx.URL], and
// [Ctx.AbsoluteURL].
func (rb *RouteBuilder) Name(name string) *RouteBuilder {
	name = strings.TrimSpace(name)
	if name != "" && rb.namePrefix != "" {
		name = rb.namePrefix + name
	}
	rb.entry.info.Name = name
	if rb.tree != nil {
		rb.tree.dirty = true
	}
	return rb
}

// Where attaches a typed [ParamConstraint] to the named path parameter on this
// route. Constraints participate in route selection and reverse URL validation,
// never authorization. It panics if param is not a non-wildcard path parameter
// on this route.
func (rb *RouteBuilder) Where(param string, constraint ParamConstraint) *RouteBuilder {
	param = strings.TrimSpace(param)
	if param == "" {
		panic("forest: Where requires a non-empty parameter name")
	}
	nc := wrapConstraint(constraint)
	status := findRouteParamKind(rb.entry.info.Path, param)
	switch status {
	case routeParamWildcard:
		panic(fmt.Sprintf("forest: Where cannot constrain wildcard parameter %q on route %q", param, rb.entry.info.Path))
	case routeParamMissing:
		panic(fmt.Sprintf("forest: Where parameter %q not found on route %q", param, rb.entry.info.Path))
	}
	if rb.entry.namedConstraints == nil {
		rb.entry.namedConstraints = make(map[string]namedConstraint)
	}
	rb.entry.namedConstraints[param] = combineConstraints(rb.entry.namedConstraints[param], nc)
	rb.entry.syncConstraintInfo()
	if rb.tree != nil {
		rb.tree.dirty = true
		rb.tree.hasConstraints = true
	}
	return rb
}

// WhereRegex attaches an anchored regular expression constraint to param on
// this route. It panics if pattern is invalid.
func (rb *RouteBuilder) WhereRegex(param, pattern string) *RouteBuilder {
	return rb.Where(param, ParamRegex(pattern))
}

// Match attaches one or more [RoutePredicate] selectors to this route.
// Predicates run during route dispatch before middleware or authorization
// guards; a non-matching predicate causes the router to try other candidates.
// Never use Match for authentication or authorization—use [RouteBuilder.Guards].
func (rb *RouteBuilder) Match(predicates ...RoutePredicate) *RouteBuilder {
	for _, p := range predicates {
		if p != nil {
			rb.entry.predicates = append(rb.entry.predicates, p)
			if rb.tree != nil {
				rb.tree.dirty = true
				rb.tree.hasPredicates = true
			}
		}
	}
	return rb
}

// Host restricts this route to requests matching any of the supplied Host
// patterns (see [MatchHost]).
func (rb *RouteBuilder) Host(hosts ...string) *RouteBuilder {
	return rb.Match(MatchHost(hosts...))
}

// ContentType restricts this route to requests whose Content-Type matches any
// of the supplied media types (see [MatchContentType]).
func (rb *RouteBuilder) ContentType(mediaTypes ...string) *RouteBuilder {
	return rb.Match(MatchContentType(mediaTypes...))
}

// Accept restricts this route to requests whose Accept header accepts any of
// the supplied media types (see [MatchAccept]).
func (rb *RouteBuilder) Accept(mediaTypes ...string) *RouteBuilder {
	return rb.Match(MatchAccept(mediaTypes...))
}

// Use attaches route-specific middleware.
func (rb *RouteBuilder) Use(mw ...Middleware) *RouteBuilder {
	rb.entry.localPipeline.middleware = append(rb.entry.localPipeline.middleware, mw...)
	return rb
}

// Guards attaches route-specific authorization guards. Guards run after a route
// is selected; a denied guard never falls through to another route or fallback.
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
	if rb.tree != nil {
		rb.tree.dirty = true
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

type fallbackSegment struct {
	literal    string
	isParam    bool
	constraint namedConstraint
}

type routeEntry struct {
	tree              *routeTree
	strictJSON        bool
	usesHTTPRequest   bool
	fallback          bool
	info              RouteInfo
	captures          []pathCapture
	inlineConstraints map[int]namedConstraint
	namedConstraints  map[string]namedConstraint
	predicates        []RoutePredicate
	fallbackSegments  []fallbackSegment
	fallbackStatic    int
	fallbackConstr    int
	handler           HandlerFunc
	groupPipeline     pipelineConfig
	localPipeline     pipelineConfig
	compiled          HandlerFunc
	filters           []ExceptionFilter
	moduleContainer   *Container
	pipes             []Pipe
	skipGlobalPrefix  bool
}

func (e *routeEntry) constraintFor(paramOrdinal int, name string) namedConstraint {
	var c namedConstraint
	if e.inlineConstraints != nil {
		c = e.inlineConstraints[paramOrdinal]
	}
	if e.namedConstraints != nil {
		if nc, ok := e.namedConstraints[name]; ok {
			c = combineConstraints(c, nc)
		}
	}
	return c
}

func (e *routeEntry) syncConstraintInfo() {
	segs := splitPath(e.info.Path)
	paramOrdinal := 0
	var out map[string]string
	for _, seg := range segs {
		if strings.HasPrefix(seg, "*") {
			break
		}
		name, _, ok := parseParamSpec(seg)
		if !ok {
			continue
		}
		if c := e.constraintFor(paramOrdinal, name); c.constraint != nil {
			if out == nil {
				out = make(map[string]string)
			}
			out[name] = c.label
		}
		paramOrdinal++
	}
	e.info.Constraints = out
}

func (e *routeEntry) cloneForVersion(v string, newPath, newPattern string) *routeEntry {
	cp := *e
	cp.info = e.info
	cp.info.Version = v
	cp.info.Versions = []string{v}
	cp.info.Path = newPath
	cp.info.Pattern = newPattern
	if e.info.Constraints != nil {
		cp.info.Constraints = maps.Clone(e.info.Constraints)
	}
	if e.inlineConstraints != nil {
		cp.inlineConstraints = maps.Clone(e.inlineConstraints)
	}
	if e.namedConstraints != nil {
		cp.namedConstraints = maps.Clone(e.namedConstraints)
	}
	if len(e.predicates) > 0 {
		cp.predicates = append([]RoutePredicate(nil), e.predicates...)
	}
	cp.groupPipeline = e.groupPipeline.clone()
	cp.localPipeline = e.localPipeline.clone()
	return &cp
}

// The trie shares nodes between methods, versions and route prefixes.
// Parameter names belong to the selected route, not the first registration.
type pathCapture struct {
	name string
	skip int  // bytes of static path preceding this capture
	tail bool // a terminal parameter or wildcard takes the rest of the path
}

// read skips the static prefix and returns the capture and remaining path.
// A wildcard may match the prefix even without a trailing slash.
func (p pathCapture) read(path string) (string, string) {
	path = path[min(p.skip, len(path)):]
	if p.tail {
		return path, ""
	}
	return splitRouteSegment(path)
}

func splitRouteSegment(path string) (string, string) {
	if i := strings.IndexByte(path, '/'); i >= 0 {
		return path[:i], path[i+1:]
	}
	return path, ""
}

func (e *routeEntry) eachPathValue(c *Ctx, set func(name, value string)) {
	path := c.capturePath
	for _, p := range e.captures {
		value, rest := p.read(path)
		set(p.name, value)
		path = rest
	}
}

const maxStaticSlice = 8

type staticChild struct {
	seg  string
	node *routeNode
}

type constrainedChild struct {
	key        string
	constraint ParamConstraint
	node       *routeNode
}

// routeNode is a segment trie node for fast HTTP path dispatch.
type routeNode struct {
	staticPrefix      string                // collapsed multi-segment single-child static chain
	staticTarget      *routeNode            // destination node for staticPrefix
	staticSlice       []staticChild         // small nodes avoid a map allocation
	staticChildren    map[string]*routeNode // used only above maxStaticSlice
	constrainedParams []constrainedChild    // checked after static, before unconstrained param
	paramChild        *routeNode
	wildcardChild     *routeNode
	handlers          map[string][]*routeEntry // HTTP method -> candidate routeEntries

	// Direct single-entry method dispatch when reqVersion == "" && len(list) == 1 && len(entry.predicates) == 0.
	getEntry    *routeEntry
	postEntry   *routeEntry
	putEntry    *routeEntry
	patchEntry  *routeEntry
	deleteEntry *routeEntry
}

func newRouteNode() *routeNode {
	return &routeNode{}
}

func (cur *routeNode) findStatic(seg string) *routeNode {
	if len(cur.staticSlice) > 0 {
		for i := range cur.staticSlice {
			if cur.staticSlice[i].seg == seg {
				return cur.staticSlice[i].node
			}
		}
		return nil
	}
	if len(cur.staticChildren) == 0 {
		return nil
	}
	return cur.staticChildren[seg]
}

func (cur *routeNode) findOrAddConstrained(nc namedConstraint) *routeNode {
	if nc.key != "" {
		for i := range cur.constrainedParams {
			if cur.constrainedParams[i].key == nc.key {
				return cur.constrainedParams[i].node
			}
		}
	}
	next := newRouteNode()
	cur.constrainedParams = append(cur.constrainedParams, constrainedChild{
		key:        nc.key,
		constraint: nc.constraint,
		node:       next,
	})
	return next
}

type routeTree struct {
	root             *routeNode
	routes           []*routeEntry
	fallbacks        []*routeEntry
	named            map[string][]*routeEntry
	duplicateNameErr error
	hasConstraints   bool
	hasPredicates    bool
	headerVersioning bool
	dirty            bool
}

func newRouteTree() *routeTree {
	return &routeTree{root: newRouteNode()}
}

func (t *routeTree) add(entry *routeEntry) {
	t.routes = append(t.routes, entry)
	if len(entry.predicates) > 0 {
		t.hasPredicates = true
	}
	t.indexEntry(entry)
	if entry.info.Name != "" {
		t.dirty = true
	}
}

func (t *routeTree) addFallback(entry *routeEntry) {
	t.fallbacks = append(t.fallbacks, entry)
	t.indexFallback(entry)
	t.dirty = true
}

func (t *routeTree) rebuild() {
	t.root = newRouteNode()
	t.hasConstraints = false
	t.hasPredicates = false
	for _, e := range t.routes {
		if len(e.predicates) > 0 {
			t.hasPredicates = true
		}
		t.indexEntry(e)
	}
	for _, fb := range t.fallbacks {
		t.indexFallback(fb)
	}
	t.root.compressStaticChain()
	t.rebuildNames()
	t.dirty = false
}

// A prefix may skip only nodes with a single possible continuation.
// Stop before every handler or alternative so ordinary backtracking and
// method, version and predicate selection still run at the target.
func (cur *routeNode) onlyStaticChild() bool {
	return len(cur.handlers) == 0 && len(cur.constrainedParams) == 0 &&
		cur.paramChild == nil && cur.wildcardChild == nil &&
		len(cur.staticSlice) == 1 && len(cur.staticChildren) == 0
}

// A partial segment (e.g. /posts matching /postscript) is never a match.
func cutStaticPrefix(path, prefix string) (string, bool) {
	rest, ok := strings.CutPrefix(path, prefix)
	if !ok || rest == "" {
		return rest, ok
	}
	return strings.CutPrefix(rest, "/")
}

func (cur *routeNode) compressStaticChain() {
	if cur.onlyStaticChild() && cur.staticSlice[0].node.onlyStaticChild() {
		var prefix strings.Builder
		prefix.WriteString(cur.staticSlice[0].seg)
		target := cur.staticSlice[0].node
		for target.onlyStaticChild() {
			prefix.WriteByte('/')
			prefix.WriteString(target.staticSlice[0].seg)
			target = target.staticSlice[0].node
		}
		cur.staticPrefix, cur.staticTarget = prefix.String(), target
		target.compressStaticChain()
		return
	}
	for i := range cur.staticSlice {
		cur.staticSlice[i].node.compressStaticChain()
	}
	for _, child := range cur.staticChildren {
		child.compressStaticChain()
	}
	for i := range cur.constrainedParams {
		cur.constrainedParams[i].node.compressStaticChain()
	}
	if cur.paramChild != nil {
		cur.paramChild.compressStaticChain()
	}
	if cur.wildcardChild != nil {
		cur.wildcardChild.compressStaticChain()
	}
}

func (t *routeTree) finalize() error {
	if t.dirty || t.named == nil {
		t.rebuild()
	}
	return t.duplicateNameErr
}

func (t *routeTree) rebuildNames() {
	t.named = make(map[string][]*routeEntry)
	t.duplicateNameErr = nil
	for _, e := range t.routes {
		name := strings.TrimSpace(e.info.Name)
		if name == "" {
			continue
		}
		existing := t.named[name]
		for _, prev := range existing {
			if versionsOverlap(prev.info, e.info) {
				if t.duplicateNameErr == nil {
					t.duplicateNameErr = fmt.Errorf("%w: %q is registered more than once (%s %s and %s %s)",
						ErrDuplicateRouteName, name, prev.info.Method, prev.info.Path, e.info.Method, e.info.Path)
				}
				break
			}
		}
		t.named[name] = append(existing, e)
	}
}

func versionsOverlap(a, b RouteInfo) bool {
	va := effectiveVersions(a)
	vb := effectiveVersions(b)
	if len(va) == 0 && len(vb) == 0 {
		return true
	}
	if len(va) == 0 || len(vb) == 0 {
		return true
	}
	for _, x := range va {
		for _, y := range vb {
			if x == y {
				return true
			}
		}
	}
	return false
}

func (t *routeTree) lookupNamed(name, reqVersion, defaultVersion string) (*routeEntry, error) {
	if t.dirty || t.named == nil {
		t.rebuildNames()
	}
	if t.duplicateNameErr != nil {
		// Only fail if the requested name itself has overlapping duplicates.
		if list := t.named[name]; len(list) > 1 {
			for i := 0; i < len(list); i++ {
				for j := i + 1; j < len(list); j++ {
					if versionsOverlap(list[i].info, list[j].info) {
						return nil, fmt.Errorf("%w: %q", ErrDuplicateRouteName, name)
					}
				}
			}
		}
	}
	list := t.named[name]
	if len(list) == 0 {
		return nil, fmt.Errorf("%w: %q", ErrRouteNotFound, name)
	}
	if reqVersion != "" {
		for _, e := range list {
			for _, v := range effectiveVersions(e.info) {
				if v == reqVersion {
					return e, nil
				}
			}
		}
		for _, e := range list {
			for _, v := range effectiveVersions(e.info) {
				if v == VersionNeutral {
					return e, nil
				}
			}
		}
		return nil, fmt.Errorf("%w: %q (version %q)", ErrRouteNotFound, name, reqVersion)
	}
	if len(list) == 1 {
		return list[0], nil
	}
	// If all versioned entries share the same path (e.g. header/media-type versioning),
	// any one generates the same URL path.
	samePath := true
	firstPath := list[0].info.Path
	for _, e := range list[1:] {
		if e.info.Path != firstPath {
			samePath = false
			break
		}
	}
	if samePath {
		return list[0], nil
	}
	// Check DefaultVersion when URI versioning produced distinct paths.
	if defaultVersion != "" {
		for _, e := range list {
			for _, v := range effectiveVersions(e.info) {
				if v == defaultVersion {
					return e, nil
				}
			}
		}
	}
	return nil, fmt.Errorf("%w: %q has multiple versioned paths; specify WithURLVersion", ErrAmbiguousRouteVersion, name)
}

func (t *routeTree) applyVersioning(cfg *VersioningConfig, globalPrefix string) {
	if cfg == nil {
		return
	}
	t.headerVersioning = cfg.Type != VersionURI
	if cfg.Type == VersionURI {
		gp := strings.TrimRight(globalPrefix, "/")
		if gp != "" && !strings.HasPrefix(gp, "/") {
			gp = "/" + gp
		}
		t.routes = expandEntriesForURI(t.routes, cfg, gp)
		t.fallbacks = expandEntriesForURI(t.fallbacks, cfg, gp)
	} else {
		applyDefaultVersion(t.routes, cfg)
		applyDefaultVersion(t.fallbacks, cfg)
	}
	t.dirty = true
}

func expandEntriesForURI(entries []*routeEntry, cfg *VersioningConfig, gp string) []*routeEntry {
	if len(entries) == 0 {
		return entries
	}
	expanded := make([]*routeEntry, 0, len(entries))
	for _, entry := range entries {
		versions := effectiveVersions(entry.info)
		if len(versions) == 0 && cfg.DefaultVersion != "" && cfg.DefaultVersion != VersionNeutral && !entry.skipGlobalPrefix {
			versions = []string{cfg.DefaultVersion}
		}
		if len(versions) == 0 {
			expanded = append(expanded, entry)
			continue
		}
		for _, v := range versions {
			newPath := entry.info.Path
			newPattern := entry.info.Pattern
			if v != VersionNeutral {
				vSeg := "/" + cfg.Prefix + v
				newPath = insertURIVersion(newPath, gp, vSeg, entry.skipGlobalPrefix)
				if newPattern != "" {
					newPattern = insertURIVersion(newPattern, gp, vSeg, entry.skipGlobalPrefix)
				}
			}
			expanded = append(expanded, entry.cloneForVersion(v, newPath, newPattern))
		}
	}
	return expanded
}

func insertURIVersion(p, gp, vSeg string, skipGlobalPrefix bool) string {
	if gp != "" && !skipGlobalPrefix && (p == gp || strings.HasPrefix(p, gp+"/")) {
		rest := strings.TrimPrefix(p, gp)
		return joinPath(joinPath(gp, vSeg), rest)
	}
	return joinPath(vSeg, p)
}

func applyDefaultVersion(entries []*routeEntry, cfg *VersioningConfig) {
	if cfg.DefaultVersion == "" {
		return
	}
	for _, entry := range entries {
		versions := effectiveVersions(entry.info)
		if len(versions) == 0 && !entry.skipGlobalPrefix {
			entry.info.Version = cfg.DefaultVersion
			entry.info.Versions = []string{cfg.DefaultVersion}
		}
	}
}

func (t *routeTree) indexFallback(entry *routeEntry) {
	segs := splitPath(entry.info.Path)
	entry.captures = nil
	entry.fallbackSegments = nil
	entry.fallbackStatic = 0
	entry.fallbackConstr = 0
	entry.syncConstraintInfo()
	if len(segs) == 0 {
		return
	}
	entry.fallbackSegments = make([]fallbackSegment, len(segs))
	skip := 0
	paramOrdinal := 0
	for i, seg := range segs {
		if strings.HasPrefix(seg, "*") {
			// Prefix wildcard stops segment matching here.
			entry.fallbackSegments = entry.fallbackSegments[:i]
			break
		}
		if name, _, ok := parseParamSpec(seg); ok {
			nc := entry.constraintFor(paramOrdinal, name)
			entry.captures = append(entry.captures, pathCapture{name: name, skip: skip, tail: false})
			entry.fallbackSegments[i] = fallbackSegment{
				isParam:    true,
				constraint: nc,
			}
			if nc.constraint != nil {
				entry.fallbackConstr++
			}
			skip = 0
			paramOrdinal++
			continue
		}
		entry.fallbackSegments[i] = fallbackSegment{literal: seg}
		entry.fallbackStatic++
		skip += len(seg) + 1
	}
}

func (t *routeTree) indexEntry(entry *routeEntry) {
	segs := splitPath(entry.info.Path)
	cur := t.root
	// Versioned entries may be shallow copies with different prefixes.
	// Each must own its offsets when the tree is rebuilt.
	entry.captures = nil
	entry.syncConstraintInfo()
	skip := 0
	paramOrdinal := 0
	for i, seg := range segs {
		cur.staticPrefix = ""
		cur.staticTarget = nil
		if strings.HasPrefix(seg, "*") {
			name := strings.TrimPrefix(seg, "*")
			if name == "" {
				name = "filepath"
			}
			if cur.wildcardChild == nil {
				cur.wildcardChild = newRouteNode()
			}
			entry.captures = append(entry.captures, pathCapture{name: name, skip: skip, tail: true})
			cur = cur.wildcardChild
			break
		}
		if name, _, ok := parseParamSpec(seg); ok {
			nc := entry.constraintFor(paramOrdinal, name)
			entry.captures = append(entry.captures, pathCapture{name: name, skip: skip, tail: i == len(segs)-1})
			if nc.constraint != nil {
				t.hasConstraints = true
				cur = cur.findOrAddConstrained(nc)
			} else {
				if cur.paramChild == nil {
					cur.paramChild = newRouteNode()
				}
				cur = cur.paramChild
			}
			skip = 0
			paramOrdinal++
			continue
		}
		skip += len(seg) + 1
		next := cur.findStatic(seg)
		if next == nil {
			next = newRouteNode()
			if cur.staticChildren == nil && len(cur.staticSlice) < maxStaticSlice {
				cur.staticSlice = append(cur.staticSlice, staticChild{seg: seg, node: next})
			} else {
				if cur.staticChildren == nil {
					cur.staticChildren = make(map[string]*routeNode, maxStaticSlice+1)
					for _, child := range cur.staticSlice {
						cur.staticChildren[child.seg] = child.node
					}
					cur.staticSlice = nil
				}
				cur.staticChildren[seg] = next
			}
		}
		cur = next
	}
	cur.staticPrefix = ""
	cur.staticTarget = nil
	if cur.handlers == nil {
		cur.handlers = make(map[string][]*routeEntry)
	}
	// Replace an existing unpredicated entry with identical version signature,
	// or append a new versioned / predicated candidate.
	list := cur.handlers[entry.info.Method]
	replaced := false
	if len(entry.predicates) == 0 {
		sig := versionSignature(entry.info)
		for i, existing := range list {
			if len(existing.predicates) == 0 && versionSignature(existing.info) == sig {
				list[i] = entry
				replaced = true
				break
			}
		}
	}
	if !replaced {
		list = append(list, entry)
	}
	cur.handlers[entry.info.Method] = list
	var fast *routeEntry
	if len(list) == 1 && len(list[0].predicates) == 0 {
		fast = list[0]
	}
	switch entry.info.Method {
	case http.MethodGet:
		cur.getEntry = fast
	case http.MethodPost:
		cur.postEntry = fast
	case http.MethodPut:
		cur.putEntry = fast
	case http.MethodPatch:
		cur.patchEntry = fast
	case http.MethodDelete:
		cur.deleteEntry = fast
	}
}

func versionSignature(info RouteInfo) string {
	if len(info.Versions) > 0 {
		return strings.Join(info.Versions, ",")
	}
	return info.Version
}

func (t *routeTree) match(method, path, reqVersion string, ctx *Ctx) (*routeEntry, []string) {
	if t.hasConstraints || t.hasPredicates {
		return t.matchAdvanced(method, path, reqVersion, RouteMatch{ctx: ctx, method: method, path: path})
	}
	node := t.root.matchNode(path)
	if node == nil || len(node.handlers) == 0 {
		return nil, nil
	}
	if reqVersion == "" {
		switch method {
		case http.MethodGet:
			if entry := node.getEntry; entry != nil {
				return entry, nil
			}
		case http.MethodPost:
			if entry := node.postEntry; entry != nil {
				return entry, nil
			}
		case http.MethodPut:
			if entry := node.putEntry; entry != nil {
				return entry, nil
			}
		case http.MethodPatch:
			if entry := node.patchEntry; entry != nil {
				return entry, nil
			}
		case http.MethodDelete:
			if entry := node.deleteEntry; entry != nil {
				return entry, nil
			}
		}
	}
	if list, ok := node.handlers[method]; ok {
		if entry := selectVersionEntry(list, reqVersion); entry != nil {
			return entry, nil
		}
	}
	// HEAD falls back to GET if registered
	if method == http.MethodHead {
		if reqVersion == "" && node.getEntry != nil {
			return node.getEntry, nil
		}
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

func (t *routeTree) matchAdvanced(method, path, reqVersion string, rm RouteMatch) (*routeEntry, []string) {
	entry, _, allowed := t.matchNodeAdvanced(t.root, method, path, reqVersion, rm)
	if entry != nil {
		return entry, nil
	}
	if len(allowed) > 1 {
		sort.Strings(allowed)
	}
	return nil, allowed
}

func (t *routeTree) matchNodeAdvanced(cur *routeNode, method, path, reqVersion string, rm RouteMatch) (*routeEntry, bool, []string) {
	for {
		if path == "" {
			if len(cur.handlers) > 0 {
				if reqVersion == "" {
					switch method {
					case http.MethodGet:
						if entry := cur.getEntry; entry != nil {
							return entry, true, nil
						}
					case http.MethodPost:
						if entry := cur.postEntry; entry != nil {
							return entry, true, nil
						}
					case http.MethodPut:
						if entry := cur.putEntry; entry != nil {
							return entry, true, nil
						}
					case http.MethodPatch:
						if entry := cur.patchEntry; entry != nil {
							return entry, true, nil
						}
					case http.MethodDelete:
						if entry := cur.deleteEntry; entry != nil {
							return entry, true, nil
						}
					}
				}
				if list, ok := cur.handlers[method]; ok {
					if entry := t.selectCandidateEntry(list, reqVersion, rm); entry != nil {
						return entry, true, nil
					}
				}
				if method == http.MethodHead {
					if reqVersion == "" && cur.getEntry != nil {
						return cur.getEntry, true, nil
					}
					if list, ok := cur.handlers[http.MethodGet]; ok {
						if entry := t.selectCandidateEntry(list, reqVersion, rm); entry != nil {
							return entry, true, nil
						}
					}
				}
				var allowed []string
				claimed := false
				for m, list := range cur.handlers {
					if hasPredicateMatch(list, rm) {
						claimed = true
						allowed = appendUniqueString(allowed, m)
					}
				}
				if claimed {
					return nil, true, allowed
				}
			}
			if cur.wildcardChild != nil && len(cur.wildcardChild.handlers) > 0 {
				return t.matchNodeAdvanced(cur.wildcardChild, method, "", reqVersion, rm)
			}
			return nil, false, nil
		}

		if cur.staticPrefix != "" {
			rest, ok := cutStaticPrefix(path, cur.staticPrefix)
			if !ok {
				return nil, false, nil
			}
			cur, path = cur.staticTarget, rest
			continue
		}
		var seg, rest string
		if i := strings.IndexByte(path, '/'); i >= 0 {
			seg, rest = path[:i], path[i+1:]
		} else {
			seg = path
		}

		// Pure static chain fast path: no branching, no recursion.
		if len(cur.constrainedParams) == 0 && cur.paramChild == nil && cur.wildcardChild == nil {
			next := cur.findStatic(seg)
			if next == nil {
				return nil, false, nil
			}
			cur = next
			path = rest
			continue
		}

		// 1. Static match (highest precedence).
		if next := cur.findStatic(seg); next != nil {
			if entry, claimed, staticAllowed := t.matchNodeAdvanced(next, method, rest, reqVersion, rm); entry != nil {
				return entry, true, nil
			} else if claimed {
				return nil, true, staticAllowed
			}
		}

		// 2. Constrained parameter matches (tried in registration order).
		// Sibling constraints share this precedence tier; if any sibling claims
		// the path & predicates (e.g. wrong method/version) and no sibling
		// matches, stop before falling through to unconstrained param or wildcard.
		var allowed []string
		constrainedClaimed := false
		for i := range cur.constrainedParams {
			if !cur.constrainedParams[i].constraint.MatchParam(seg) {
				continue
			}
			if entry, claimed, branchAllowed := t.matchNodeAdvanced(cur.constrainedParams[i].node, method, rest, reqVersion, rm); entry != nil {
				return entry, true, nil
			} else if claimed {
				constrainedClaimed = true
				for _, m := range branchAllowed {
					allowed = appendUniqueString(allowed, m)
				}
			}
		}
		if constrainedClaimed {
			return nil, true, allowed
		}

		// 3. Unconstrained parameter match (:id or {id}).
		if cur.paramChild != nil {
			if entry, claimed, paramAllowed := t.matchNodeAdvanced(cur.paramChild, method, rest, reqVersion, rm); entry != nil {
				return entry, true, nil
			} else if claimed {
				return nil, true, paramAllowed
			}
		}

		// 4. Wildcard match (*filepath).
		if cur.wildcardChild != nil {
			return t.matchNodeAdvanced(cur.wildcardChild, method, "", reqVersion, rm)
		}

		return nil, false, nil
	}
}

func hasPredicateMatch(list []*routeEntry, rm RouteMatch) bool {
	for _, e := range list {
		if ok, _ := evalPredicates(e.predicates, rm); ok {
			return true
		}
	}
	return false
}

type routeParamKind uint8

const (
	routeParamMissing routeParamKind = iota
	routeParamSingle
	routeParamWildcard
)

func findRouteParamKind(routePath, target string) routeParamKind {
	foundSingle := false
	for _, seg := range splitPath(routePath) {
		if strings.HasPrefix(seg, "*") {
			name := strings.TrimPrefix(seg, "*")
			if name == "" {
				name = "filepath"
			}
			if name == target {
				return routeParamWildcard
			}
			break
		}
		if name, _, ok := parseParamSpec(seg); ok && name == target {
			foundSingle = true
		}
	}
	if foundSingle {
		return routeParamSingle
	}
	return routeParamMissing
}

func (t *routeTree) selectCandidateEntry(list []*routeEntry, reqVersion string, rm RouteMatch) *routeEntry {
	var best *routeEntry
	bestTier := 0
	var bestScore matchScore
	for _, e := range list {
		tier := t.entryVersionTier(e, reqVersion, len(list))
		if tier == 0 {
			continue
		}
		ok, score := evalPredicates(e.predicates, rm)
		if !ok {
			continue
		}
		if best == nil || tier > bestTier || (tier == bestTier && score.betterThan(bestScore)) {
			best = e
			bestTier = tier
			bestScore = score
		}
	}
	return best
}

func (t *routeTree) entryVersionTier(e *routeEntry, reqVersion string, listLen int) int {
	if !t.headerVersioning {
		return 1
	}
	versions := effectiveVersions(e.info)
	if len(versions) == 0 {
		return 1
	}
	isNeutral := false
	for _, v := range versions {
		if reqVersion != "" && v == reqVersion {
			return 3
		}
		if v == VersionNeutral {
			isNeutral = true
		}
	}
	if isNeutral {
		return 2
	}
	if reqVersion == "" && listLen == 1 {
		return 1
	}
	return 0
}

func (t *routeTree) matchFallback(method, path, reqVersion string, ctx *Ctx) *routeEntry {
	if len(t.fallbacks) == 0 {
		return nil
	}
	rm := RouteMatch{ctx: ctx, method: method, path: path}
	var best *routeEntry
	var bestTier int
	var bestScore matchScore
	for _, fb := range t.fallbacks {
		tier := t.entryVersionTier(fb, reqVersion, 0)
		if tier == 0 {
			continue
		}
		if !matchFallbackPrefix(fb.fallbackSegments, path) {
			continue
		}
		ok, score := evalPredicates(fb.predicates, rm)
		if !ok {
			continue
		}
		if best == nil || fallbackBetter(fb, tier, score, best, bestTier, bestScore) {
			best = fb
			bestTier = tier
			bestScore = score
		}
	}
	return best
}

func matchFallbackPrefix(prefix []fallbackSegment, path string) bool {
	if len(prefix) == 0 {
		return true
	}
	cur := path
	for _, seg := range prefix {
		if cur == "" {
			return false
		}
		part, rest := splitRouteSegment(cur)
		if seg.isParam {
			if seg.constraint.constraint != nil && !seg.constraint.match(part) {
				return false
			}
		} else if part != seg.literal {
			return false
		}
		cur = rest
	}
	return true
}

func fallbackBetter(a *routeEntry, aTier int, aScore matchScore, b *routeEntry, bTier int, bScore matchScore) bool {
	if len(a.fallbackSegments) != len(b.fallbackSegments) {
		return len(a.fallbackSegments) > len(b.fallbackSegments)
	}
	if a.fallbackStatic != b.fallbackStatic {
		return a.fallbackStatic > b.fallbackStatic
	}
	if a.fallbackConstr != b.fallbackConstr {
		return a.fallbackConstr > b.fallbackConstr
	}
	if aTier != bTier {
		return aTier > bTier
	}
	if aScore.betterThan(bScore) {
		return true
	}
	if bScore.betterThan(aScore) {
		return false
	}
	// When two fallbacks on the exact same group have equal specificity, the later registration wins.
	return true
}

func appendUniqueString(slice []string, val string) []string {
	for _, s := range slice {
		if s == val {
			return slice
		}
	}
	return append(slice, val)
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
	for {
		if path == "" {
			if len(cur.handlers) > 0 {
				return cur
			}
			if cur.wildcardChild != nil && len(cur.wildcardChild.handlers) > 0 {
				return cur.wildcardChild
			}
			return nil
		}
		if cur.staticPrefix != "" {
			rest, ok := cutStaticPrefix(path, cur.staticPrefix)
			if !ok {
				return nil
			}
			cur, path = cur.staticTarget, rest
			continue
		}
		var seg, rest string
		if i := strings.IndexByte(path, '/'); i >= 0 {
			seg, rest = path[:i], path[i+1:]
		} else {
			seg = path
		}

		// 1. Static match (highest precedence)
		if next := cur.findStatic(seg); next != nil {
			if cur.paramChild == nil && cur.wildcardChild == nil {
				cur = next
				path = rest
				continue
			}
			if matched := next.matchNode(rest); matched != nil {
				return matched
			}
		}
		// 2. Parameter match (:id or {id})
		if cur.paramChild != nil {
			if cur.wildcardChild == nil {
				cur = cur.paramChild
				path = rest
				continue
			}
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
}

func parseParamSegment(seg string) (string, bool) {
	name, _, ok := parseParamSpec(seg)
	return name, ok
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

func adaptRouteHandler(handler any) (rh RouteHandler, usesHTTPRequest bool) {
	switch h := handler.(type) {
	case RouteHandler:
		return h, false
	case HandlerFunc:
		return plainRouteHandler{fn: h}, false
	case func(*Ctx) error:
		return plainRouteHandler{fn: h}, false
	case func(http.ResponseWriter, *http.Request):
		return plainRouteHandler{fn: func(c *Ctx) error {
			h(c.Response(), c.Request())
			return nil
		}}, true
	case http.Handler:
		return plainRouteHandler{fn: func(c *Ctx) error {
			h.ServeHTTP(c.Response(), c.Request())
			return nil
		}}, true
	default:
		panic("forest: unsupported route handler type")
	}
}

// Router registers HTTP routes with prefixes, groups, typed path constraints,
// match predicates, fallbacks, and pipeline layers.
// Use [HandleJSON] for a validated body and [RouteBuilder.Guards] for
// authorization checks before decoding. A standard net/http handler can read
// :id or {id} with r.PathValue("id"). See [HeaderGuard] and [TenantSession].
type Router struct {
	tree             *routeTree
	prefix           string
	namePrefix       string
	moduleName       string
	tags             []string
	versions         []string
	constraints      map[string]namedConstraint
	predicates       []RoutePredicate
	skipGlobalPrefix bool
	pipeline         pipelineConfig
}

// Group creates a sub-router sharing a path prefix and inheriting the parent's
// middleware, guards, interceptors, pipes, filters, versions, name prefix,
// path constraints, match predicates, and OpenAPI tags.
func (r *Router) Group(prefix string, mw ...Middleware) *Router {
	p := r.pipeline.clone()
	p.middleware = append(p.middleware, mw...)
	var constraints map[string]namedConstraint
	if len(r.constraints) > 0 {
		constraints = maps.Clone(r.constraints)
	}
	return &Router{
		tree:             r.tree,
		prefix:           joinPath(r.prefix, prefix),
		namePrefix:       r.namePrefix,
		moduleName:       r.moduleName,
		tags:             append([]string(nil), r.tags...),
		versions:         append([]string(nil), r.versions...),
		constraints:      constraints,
		predicates:       append([]RoutePredicate(nil), r.predicates...),
		skipGlobalPrefix: r.skipGlobalPrefix,
		pipeline:         p,
	}
}

// NamePrefix appends a prefix prepended to route names registered on this
// router/group and its sub-groups (e.g. "admin.").
func (r *Router) NamePrefix(prefix string) *Router {
	r.namePrefix += strings.TrimSpace(prefix)
	return r
}

// Where registers a default [ParamConstraint] for the named parameter on routes
// and sub-groups created from this router.
func (r *Router) Where(param string, constraint ParamConstraint) *Router {
	param = strings.TrimSpace(param)
	if param == "" {
		panic("forest: Where requires a non-empty parameter name")
	}
	nc := wrapConstraint(constraint)
	if r.constraints == nil {
		r.constraints = make(map[string]namedConstraint)
	}
	r.constraints[param] = combineConstraints(r.constraints[param], nc)
	return r
}

// WhereRegex registers a default anchored regular expression constraint for
// param on this router/group.
func (r *Router) WhereRegex(param, pattern string) *Router {
	return r.Where(param, ParamRegex(pattern))
}

// Match attaches one or more [RoutePredicate] selectors inherited by all routes,
// sub-groups, and fallbacks registered on this router/group. Predicates select
// routes; use [Router.Guards] for authorization.
func (r *Router) Match(predicates ...RoutePredicate) *Router {
	for _, p := range predicates {
		if p != nil {
			r.predicates = append(r.predicates, p)
		}
	}
	return r
}

// Host restricts routes and fallbacks registered on this router/group to
// requests matching any of the supplied Host patterns (see [MatchHost]).
func (r *Router) Host(hosts ...string) *Router {
	return r.Match(MatchHost(hosts...))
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

// Guards adds authorization guards to this router/group. Guards run after a
// route (or group fallback) is selected and never fall through when denied.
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

// Fallback registers a group-specific fallback handler invoked when no route
// matches an incoming request under this router's prefix and predicates.
// Existing 405 Method Not Allowed responses and denied authorization guards
// never fall through to a fallback. Fallbacks inherit the group's middleware,
// guards, interceptors, exception filters, path parameters, constraints,
// versions, and predicates, and are excluded from OpenAPI route listings.
func (r *Router) Fallback(handler any) *RouteBuilder {
	rh, usesHTTPRequest := adaptRouteHandler(handler)
	prefixPath := r.prefix
	if prefixPath == "" {
		prefixPath = "/"
	}
	cleanPath, pattern, inline := parseRoutePattern(prefixPath)
	var defaultVer string
	if len(r.versions) > 0 {
		defaultVer = r.versions[0]
	}
	var named map[string]namedConstraint
	if len(r.constraints) > 0 {
		named = maps.Clone(r.constraints)
	}
	entry := &routeEntry{
		tree:     r.tree,
		fallback: true,
		info: RouteInfo{
			Path:     cleanPath,
			Pattern:  pattern,
			Version:  defaultVer,
			Versions: append([]string(nil), r.versions...),
			Module:   r.moduleName,
		},
		inlineConstraints: inline,
		namedConstraints:  named,
		predicates:        append([]RoutePredicate(nil), r.predicates...),
		handler:           rh.toHandlerFunc(),
		usesHTTPRequest:   usesHTTPRequest,
		groupPipeline:     r.pipeline.clone(),
		skipGlobalPrefix:  r.skipGlobalPrefix,
	}
	r.tree.addFallback(entry)
	return &RouteBuilder{entry: entry, tree: r.tree, namePrefix: r.namePrefix}
}

// Add registers a route for any HTTP method. handler may be a forest.HandlerFunc,
// func(*forest.Ctx) error, a typed RouteHandler such as [HandleJSON],
// or a standard http.Handler / http.HandlerFunc. Use r.PathValue("id") for
// :id and {id} segments in net/http handlers.
func (r *Router) Add(method, path string, handler any) *RouteBuilder {
	fullPath := joinPath(r.prefix, path)
	cleanPath, pattern, inline := parseRoutePattern(fullPath)
	rh, usesHTTPRequest := adaptRouteHandler(handler)

	var defaultVer string
	if len(r.versions) > 0 {
		defaultVer = r.versions[0]
	}
	var named map[string]namedConstraint
	if len(r.constraints) > 0 {
		named = maps.Clone(r.constraints)
	}
	entry := &routeEntry{
		tree: r.tree,
		info: RouteInfo{
			Method:   strings.ToUpper(method),
			Path:     cleanPath,
			Pattern:  pattern,
			Version:  defaultVer,
			Versions: append([]string(nil), r.versions...),
			Module:   r.moduleName,
			Tags:     append([]string(nil), r.tags...),
			ReqType:  rh.reqType(),
			ResType:  rh.resType(),
		},
		inlineConstraints: inline,
		namedConstraints:  named,
		predicates:        append([]RoutePredicate(nil), r.predicates...),
		handler:           rh.toHandlerFunc(),
		usesHTTPRequest:   usesHTTPRequest,
		groupPipeline:     r.pipeline.clone(),
		skipGlobalPrefix:  r.skipGlobalPrefix,
	}
	_, entry.strictJSON = rh.(strictJSONRoute)
	r.tree.add(entry)
	builder := &RouteBuilder{entry: entry, tree: r.tree, namePrefix: r.namePrefix}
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
