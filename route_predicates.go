package forest

import (
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
)

// RouteMatch exposes read-only request metadata during route selection.
// Match predicates inspect RouteMatch to choose between candidate routes before
// middleware or authorization guards execute.
type RouteMatch struct {
	ctx    *Ctx
	method string
	path   string
}

// Method returns the HTTP request method.
func (m RouteMatch) Method() string { return m.method }

// Path returns the request URL path (with leading slash).
func (m RouteMatch) Path() string {
	if m.path == "" {
		return "/"
	}
	if m.path[0] == '/' {
		return m.path
	}
	return "/" + m.path
}

// Host returns the request Host value (including any port).
func (m RouteMatch) Host() string {
	if m.ctx == nil {
		return ""
	}
	if b := m.ctx.unbuilt(); b != nil {
		return b.Host
	}
	return m.ctx.httpRequest().Host
}

// Hostname returns the lowercase request hostname without port or IPv6 brackets.
func (m RouteMatch) Hostname() string {
	return normalizeHostname(m.Host())
}

// Header returns the first value associated with the given header name.
func (m RouteMatch) Header(name string) string {
	if m.ctx == nil {
		return ""
	}
	return m.ctx.Header(name)
}

// HeaderValues returns all values associated with the given header name.
func (m RouteMatch) HeaderValues(name string) []string {
	if m.ctx == nil || name == "" {
		return nil
	}
	if b := m.ctx.unbuilt(); b != nil {
		return b.headerValues(name)
	}
	return m.ctx.httpRequest().Header.Values(name)
}

// Query returns the first value for the given query parameter.
func (m RouteMatch) Query(name string) string {
	if m.ctx == nil {
		return ""
	}
	return m.ctx.Query(name)
}

// HasQuery reports whether the query parameter is present in the query string.
func (m RouteMatch) HasQuery(name string) bool {
	if m.ctx == nil {
		return false
	}
	_, ok := lookupQuery(m.ctx.rawQuery(), name)
	return ok
}

// Scheme returns "https" only when the incoming connection has active TLS
// (r.TLS != nil), and "http" otherwise. It does not trust unverified URL.Scheme
// values or forwarded proxy headers.
func (m RouteMatch) Scheme() string {
	if m.ctx == nil {
		return "http"
	}
	if b := m.ctx.unbuilt(); b != nil {
		return "http"
	}
	if m.ctx.httpRequest().TLS != nil {
		return "https"
	}
	return "http"
}

// ContentType returns the request Content-Type header value.
func (m RouteMatch) ContentType() string { return m.Header("Content-Type") }

// Accept returns the first Accept header value.
func (m RouteMatch) Accept() string { return m.Header("Accept") }

// Request returns the underlying *http.Request for custom predicates.
func (m RouteMatch) Request() *http.Request {
	if m.ctx == nil {
		return nil
	}
	return m.ctx.Request()
}

func (b *BufferedRequest) headerValues(key string) []string {
	if key == "" || equalASCII(key, "Host") || strings.IndexByte(key, ':') >= 0 {
		return nil
	}
	var out []string
	for rest := b.Header; rest != ""; {
		line := rest
		if i := strings.IndexByte(rest, '\n'); i >= 0 {
			line, rest = rest[:i], rest[i+1:]
		} else {
			rest = ""
		}
		if n := len(key); len(line) > n && line[n] == ':' && equalASCII(line[:n], key) {
			out = append(out, strings.Trim(line[n+1:], " \t\r"))
		}
	}
	return out
}

// RoutePredicate selects whether a candidate route matches an incoming request
// during dispatch. Predicates are strictly for route selection (such as host or
// media-type routing), never for authentication or authorization. Attach a
// [Guard] via Guards() for access control so denied requests never fall through
// to another route or fallback.
type RoutePredicate interface {
	Match(req RouteMatch) bool
}

// RoutePredicateFunc adapts a function to [RoutePredicate].
type RoutePredicateFunc func(req RouteMatch) bool

// Match invokes f(req).
func (f RoutePredicateFunc) Match(req RouteMatch) bool {
	if f == nil {
		return false
	}
	return f(req)
}

// matchScore ranks matching candidates when multiple routes share the same
// path, method, and version (e.g. Accept content negotiation, Content-Type
// specificity, and exact vs wildcard Host matching).
type matchScore struct {
	hasAccept    bool
	acceptQ      int // 0..1000 (q-value scaled by 1000)
	acceptSpec   int // 0: */*, 1: type/*, 2: type/subtype, +param matches
	specificity  int // sum of host/content-type specificity across predicates
	predCount    int
	hasPredicate bool
}

func (a matchScore) betterThan(b matchScore) bool {
	// Any predicated match beats an unpredicated default route.
	if a.hasPredicate != b.hasPredicate {
		return a.hasPredicate
	}
	// If both used Accept negotiation, prefer higher q-value, then higher media specificity.
	if a.hasAccept && b.hasAccept {
		if a.acceptQ != b.acceptQ {
			return a.acceptQ > b.acceptQ
		}
		if a.acceptSpec != b.acceptSpec {
			return a.acceptSpec > b.acceptSpec
		}
	}
	if a.specificity != b.specificity {
		return a.specificity > b.specificity
	}
	if a.predCount != b.predCount {
		return a.predCount > b.predCount
	}
	return false
}

type scoredPredicate interface {
	RoutePredicate
	matchScored(req RouteMatch) (ok bool, hasAccept bool, q int, acceptSpec int, specificity int)
}

/* ───────────────────────── Host Predicates ───────────────────────── */

type hostPattern struct {
	raw      string
	withPort bool
	wildcard bool
	suffix   string // ".example.com" when wildcard
}

type hostPredicate struct {
	patterns []hostPattern
}

// MatchHost matches requests whose Host header matches any of the supplied
// patterns (case-insensitive).
//
// Patterns without a port (e.g. "api.example.com") match regardless of port.
// Patterns with a port (e.g. "api.example.com:8443" or "[::1]:8080") require
// that exact port. Leading wildcard subdomains (e.g. "*.example.com") match
// one or more subdomain labels without matching the apex domain itself.
func MatchHost(hosts ...string) RoutePredicate {
	patterns := make([]hostPattern, 0, len(hosts))
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if strings.HasPrefix(h, "*.") {
			suffix := h[1:] // ".example.com"
			if len(suffix) <= 1 || strings.Contains(suffix, "*") {
				panic("forest: invalid wildcard host pattern " + h)
			}
			patterns = append(patterns, hostPattern{
				raw:      h,
				wildcard: true,
				suffix:   suffix,
			})
			continue
		}
		// Check whether pattern explicitly specifies a port.
		if _, _, err := net.SplitHostPort(h); err == nil {
			patterns = append(patterns, hostPattern{
				raw:      h,
				withPort: true,
			})
			continue
		}
		patterns = append(patterns, hostPattern{
			raw: normalizeHostname(h),
		})
	}
	if len(patterns) == 0 {
		panic("forest: MatchHost requires at least one host pattern")
	}
	return hostPredicate{patterns: patterns}
}

func (p hostPredicate) Match(req RouteMatch) bool {
	ok, _, _, _, _ := p.matchScored(req)
	return ok
}

func (p hostPredicate) matchScored(req RouteMatch) (bool, bool, int, int, int) {
	rawHost := strings.TrimSpace(req.Host())
	if rawHost == "" {
		return false, false, 0, 0, 0
	}
	hostLower := strings.ToLower(rawHost)
	hostOnly := normalizeHostname(hostLower)
	matched := false
	bestSpec := 0
	for _, pat := range p.patterns {
		if pat.withPort {
			if hostLower == pat.raw {
				return true, false, 0, 0, 3
			}
			continue
		}
		if pat.wildcard {
			if matchWildcardHost(hostOnly, pat.suffix) {
				matched = true
				if bestSpec < 1 {
					bestSpec = 1
				}
			}
			continue
		}
		if hostOnly == pat.raw {
			matched = true
			if bestSpec < 2 {
				bestSpec = 2
			}
		}
	}
	return matched, false, 0, 0, bestSpec
}

func matchWildcardHost(host, suffix string) bool {
	if len(host) <= len(suffix) || !strings.HasSuffix(host, suffix) {
		return false
	}
	prefix := host[:len(host)-len(suffix)]
	if prefix == "" || prefix[0] == '.' || prefix[len(prefix)-1] == '.' || strings.Contains(prefix, "..") {
		return false
	}
	return true
}

func normalizeHostname(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		return host
	}
	// Bare bracketed IPv6 without port, e.g. "[::1]".
	if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") {
		return raw[1 : len(raw)-1]
	}
	return raw
}

/* ───────────────────────── Media Type Predicates ───────────────────────── */

type parsedMediaType struct {
	typ     string
	subtype string
	params  map[string]string
}

func parseMediaSpec(raw string) (parsedMediaType, bool) {
	mt, params, err := mime.ParseMediaType(strings.TrimSpace(raw))
	if err != nil {
		return parsedMediaType{}, false
	}
	typ, sub, ok := strings.Cut(mt, "/")
	if !ok || typ == "" || sub == "" {
		return parsedMediaType{}, false
	}
	return parsedMediaType{
		typ:     strings.ToLower(typ),
		subtype: strings.ToLower(sub),
		params:  params,
	}, true
}

func (pat parsedMediaType) matchesRequestType(actual parsedMediaType) bool {
	if pat.typ != "*" && pat.typ != actual.typ {
		return false
	}
	if pat.subtype != "*" && pat.subtype != actual.subtype {
		return false
	}
	for k, v := range pat.params {
		av, ok := actual.params[k]
		if !ok || !strings.EqualFold(av, v) {
			return false
		}
	}
	return true
}

type contentTypePredicate struct {
	specs []parsedMediaType
}

// MatchContentType matches requests whose Content-Type header matches any of
// the supplied media types (e.g. "application/json", "text/*", or
// "application/json; profile=v2"). Request parameters such as charset are
// ignored unless the pattern explicitly requires them.
func MatchContentType(mediaTypes ...string) RoutePredicate {
	specs := make([]parsedMediaType, 0, len(mediaTypes))
	for _, mt := range mediaTypes {
		p, ok := parseMediaSpec(mt)
		if !ok {
			panic("forest: invalid media type " + mt)
		}
		specs = append(specs, p)
	}
	if len(specs) == 0 {
		panic("forest: MatchContentType requires at least one media type")
	}
	return contentTypePredicate{specs: specs}
}

func (p contentTypePredicate) Match(req RouteMatch) bool {
	ok, _, _, _, _ := p.matchScored(req)
	return ok
}

func (p contentTypePredicate) matchScored(req RouteMatch) (bool, bool, int, int, int) {
	ct := strings.TrimSpace(req.ContentType())
	if ct == "" {
		return false, false, 0, 0, 0
	}
	actual, ok := parseMediaSpec(ct)
	if !ok {
		return false, false, 0, 0, 0
	}
	matched := false
	bestSpec := -1
	for _, spec := range p.specs {
		if !spec.matchesRequestType(actual) {
			continue
		}
		s := 0
		if spec.typ != "*" {
			s = 1
			if spec.subtype != "*" {
				s = 2
			}
		}
		s += len(spec.params)
		if !matched || s > bestSpec {
			matched = true
			bestSpec = s
		}
	}
	if !matched {
		return false, false, 0, 0, 0
	}
	return true, false, 0, 0, bestSpec
}

type acceptPredicate struct {
	offers []parsedMediaType
}

// MatchAccept matches requests whose Accept header accepts any of the supplied
// media types according to RFC 9110 media range rules, including q-values and
// q=0 exclusions. Requests without an Accept header do not match; register an
// unpredicated default route alongside MatchAccept routes to handle requests
// that omit Accept.
func MatchAccept(mediaTypes ...string) RoutePredicate {
	offers := make([]parsedMediaType, 0, len(mediaTypes))
	for _, mt := range mediaTypes {
		p, ok := parseMediaSpec(mt)
		if !ok {
			panic("forest: invalid Accept media type " + mt)
		}
		delete(p.params, "q")
		offers = append(offers, p)
	}
	if len(offers) == 0 {
		panic("forest: MatchAccept requires at least one media type")
	}
	return acceptPredicate{offers: offers}
}

func (p acceptPredicate) Match(req RouteMatch) bool {
	ok, _, _, _, _ := p.matchScored(req)
	return ok
}

type acceptRange struct {
	typ     string
	subtype string
	params  map[string]string
	q       int // 0..1000
}

func (p acceptPredicate) matchScored(req RouteMatch) (bool, bool, int, int, int) {
	headers := req.HeaderValues("Accept")
	if len(headers) == 0 {
		return false, true, 0, 0, 0
	}
	var ranges []acceptRange
	for _, hdr := range headers {
		for _, part := range strings.Split(hdr, ",") {
			r, ok := parseAcceptRange(part)
			if ok {
				ranges = append(ranges, r)
			}
		}
	}
	if len(ranges) == 0 {
		return false, true, 0, 0, 0
	}

	bestMatched := false
	bestQ := 0
	bestSpec := -1
	for _, offer := range p.offers {
		// Per RFC 9110 §12.5.1, the most specific matching media range in Accept
		// determines the effective quality value for this offer (so "application/json;q=0"
		// overrides "*/*;q=0.5").
		offerMatched := false
		offerSpec := -1
		offerQ := 0
		for _, r := range ranges {
			spec, ok := matchOfferAgainstRange(offer, r)
			if !ok {
				continue
			}
			if !offerMatched || spec > offerSpec || (spec == offerSpec && r.q > offerQ) {
				offerMatched = true
				offerSpec = spec
				offerQ = r.q
			}
		}
		if offerMatched && offerQ > 0 {
			if !bestMatched || offerQ > bestQ || (offerQ == bestQ && offerSpec > bestSpec) {
				bestMatched = true
				bestQ = offerQ
				bestSpec = offerSpec
			}
		}
	}
	return bestMatched, true, bestQ, bestSpec, 0
}

func parseAcceptRange(raw string) (acceptRange, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return acceptRange{}, false
	}
	mt, params, err := mime.ParseMediaType(raw)
	if err != nil {
		return acceptRange{}, false
	}
	typ, sub, ok := strings.Cut(mt, "/")
	if !ok || typ == "" || sub == "" {
		return acceptRange{}, false
	}
	if typ == "*" && sub != "*" {
		return acceptRange{}, false
	}
	q := 1000
	if qStr, hasQ := params["q"]; hasQ {
		parsed, ok := parseQValue(qStr)
		if !ok {
			return acceptRange{}, false
		}
		q = parsed
		delete(params, "q")
	}
	return acceptRange{
		typ:     strings.ToLower(typ),
		subtype: strings.ToLower(sub),
		params:  params,
		q:       q,
	}, true
}

func parseQValue(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 5 {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f < 0 || f > 1 {
		return 0, false
	}
	// Reject non-RFC forms like "+0.5" or "1e0".
	for i := 0; i < len(s); i++ {
		if !((s[i] >= '0' && s[i] <= '9') || s[i] == '.') {
			return 0, false
		}
	}
	return int(f*1000 + 0.5), true
}

func matchOfferAgainstRange(offer parsedMediaType, r acceptRange) (int, bool) {
	spec := 0
	if r.typ != "*" {
		if offer.typ != "*" && r.typ != offer.typ {
			return 0, false
		}
		spec = 1
		if r.subtype != "*" {
			if offer.subtype != "*" && r.subtype != offer.subtype {
				return 0, false
			}
			spec = 2
		}
	}
	// Every parameter requested by the Accept range must match the offered media type.
	for k, v := range r.params {
		ov, ok := offer.params[k]
		if !ok || !strings.EqualFold(ov, v) {
			return 0, false
		}
		spec++
	}
	// Every parameter required by the offered media type must match if Accept specified it.
	for k, v := range offer.params {
		if rv, ok := r.params[k]; ok && !strings.EqualFold(rv, v) {
			return 0, false
		}
	}
	return spec, true
}

/* ───────────────────────── Header / Query / Scheme / Combinator Predicates ───────────────────────── */

// MatchHeader matches when any value of the named HTTP header equals value.
func MatchHeader(name, value string) RoutePredicate {
	if strings.TrimSpace(name) == "" {
		panic("forest: MatchHeader requires a header name")
	}
	return RoutePredicateFunc(func(req RouteMatch) bool {
		for _, v := range req.HeaderValues(name) {
			if v == value {
				return true
			}
		}
		return false
	})
}

// MatchHeaderExists matches when the named HTTP header is present and non-empty.
func MatchHeaderExists(name string) RoutePredicate {
	if strings.TrimSpace(name) == "" {
		panic("forest: MatchHeaderExists requires a header name")
	}
	return RoutePredicateFunc(func(req RouteMatch) bool {
		return strings.TrimSpace(req.Header(name)) != ""
	})
}

// MatchQuery matches when query parameter name equals value.
func MatchQuery(name, value string) RoutePredicate {
	if name == "" {
		panic("forest: MatchQuery requires a query parameter name")
	}
	return RoutePredicateFunc(func(req RouteMatch) bool {
		return req.HasQuery(name) && req.Query(name) == value
	})
}

// MatchQueryExists matches when query parameter name is present in the query string.
func MatchQueryExists(name string) RoutePredicate {
	if name == "" {
		panic("forest: MatchQueryExists requires a query parameter name")
	}
	return RoutePredicateFunc(func(req RouteMatch) bool {
		return req.HasQuery(name)
	})
}

// MatchScheme matches the transport scheme ("http" or "https", case-insensitive).
func MatchScheme(scheme string) RoutePredicate {
	want := strings.ToLower(strings.TrimSpace(scheme))
	if want == "" {
		panic("forest: MatchScheme requires a scheme")
	}
	return RoutePredicateFunc(func(req RouteMatch) bool {
		return req.Scheme() == want
	})
}

type allPredicate struct {
	preds []RoutePredicate
}

// MatchAll matches only when every supplied predicate matches.
func MatchAll(preds ...RoutePredicate) RoutePredicate {
	filtered := make([]RoutePredicate, 0, len(preds))
	for _, p := range preds {
		if p != nil {
			filtered = append(filtered, p)
		}
	}
	return allPredicate{preds: filtered}
}

func (p allPredicate) Match(req RouteMatch) bool {
	ok, _, _, _, _ := p.matchScored(req)
	return ok
}

func (p allPredicate) matchScored(req RouteMatch) (bool, bool, int, int, int) {
	var hasAccept bool
	var bestQ, bestSpec, totalSpec int
	for _, child := range p.preds {
		if sp, ok := child.(scoredPredicate); ok {
			matched, ha, q, spec, extraSpec := sp.matchScored(req)
			if !matched {
				return false, false, 0, 0, 0
			}
			totalSpec += extraSpec
			if ha {
				if !hasAccept || q < bestQ || (q == bestQ && spec > bestSpec) {
					hasAccept = true
					bestQ = q
					bestSpec = spec
				}
			}
			continue
		}
		if !child.Match(req) {
			return false, false, 0, 0, 0
		}
	}
	return true, hasAccept, bestQ, bestSpec, totalSpec
}

type anyPredicate struct {
	preds []RoutePredicate
}

// MatchAny matches when at least one supplied predicate matches.
func MatchAny(preds ...RoutePredicate) RoutePredicate {
	filtered := make([]RoutePredicate, 0, len(preds))
	for _, p := range preds {
		if p != nil {
			filtered = append(filtered, p)
		}
	}
	return anyPredicate{preds: filtered}
}

func (p anyPredicate) Match(req RouteMatch) bool {
	ok, _, _, _, _ := p.matchScored(req)
	return ok
}

func (p anyPredicate) matchScored(req RouteMatch) (bool, bool, int, int, int) {
	matchedAny := false
	hasAccept := false
	bestQ := 0
	bestSpec := -1
	bestExtra := 0
	for _, child := range p.preds {
		if sp, ok := child.(scoredPredicate); ok {
			matched, ha, q, spec, extraSpec := sp.matchScored(req)
			if !matched {
				continue
			}
			matchedAny = true
			if extraSpec > bestExtra {
				bestExtra = extraSpec
			}
			if ha && (!hasAccept || q > bestQ || (q == bestQ && spec > bestSpec)) {
				hasAccept = true
				bestQ = q
				bestSpec = spec
			}
			continue
		}
		if child.Match(req) {
			matchedAny = true
		}
	}
	return matchedAny, hasAccept, bestQ, bestSpec, bestExtra
}

type notPredicate struct {
	pred RoutePredicate
}

// MatchNot inverts the result of pred.
func MatchNot(pred RoutePredicate) RoutePredicate {
	if pred == nil {
		panic("forest: MatchNot requires a non-nil predicate")
	}
	return notPredicate{pred: pred}
}

func (p notPredicate) Match(req RouteMatch) bool {
	return !p.pred.Match(req)
}

func evalPredicates(preds []RoutePredicate, req RouteMatch) (bool, matchScore) {
	if len(preds) == 0 {
		return true, matchScore{}
	}
	score := matchScore{
		predCount:    len(preds),
		hasPredicate: true,
	}
	for _, p := range preds {
		if sp, ok := p.(scoredPredicate); ok {
			matched, ha, q, spec, extraSpec := sp.matchScored(req)
			if !matched {
				return false, matchScore{}
			}
			score.specificity += extraSpec
			if ha {
				if !score.hasAccept || q < score.acceptQ || (q == score.acceptQ && spec > score.acceptSpec) {
					score.hasAccept = true
					score.acceptQ = q
					score.acceptSpec = spec
				}
			}
			continue
		}
		if !p.Match(req) {
			return false, matchScore{}
		}
	}
	return true, score
}
