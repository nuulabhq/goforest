package forest

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

var (
	// ErrRouteNotFound is returned when reverse URL generation references an
	// unregistered route name.
	ErrRouteNotFound = errors.New("forest: route not found")
	// ErrDuplicateRouteName is returned when two routes claim the same name
	// within the same API version scope.
	ErrDuplicateRouteName = errors.New("forest: duplicate route name")
	// ErrMissingRouteParam is returned when a required path parameter is omitted
	// or empty during reverse URL generation.
	ErrMissingRouteParam = errors.New("forest: missing route parameter")
	// ErrInvalidRouteParam is returned when a parameter value fails its route
	// constraint during reverse URL generation.
	ErrInvalidRouteParam = errors.New("forest: invalid route parameter")
	// ErrAmbiguousRouteVersion is returned when a named route expands to multiple
	// distinct URI-versioned paths and no version was selected via WithURLVersion.
	ErrAmbiguousRouteVersion = errors.New("forest: ambiguous route version")
	// ErrInvalidURLBase is returned when WithURLBase receives an invalid base URL.
	ErrInvalidURLBase = errors.New("forest: invalid base URL")
)

type urlOptions struct {
	base     string
	version  string
	query    url.Values
	fragment string
}

// URLOption configures reverse URL generation in [App.URL], [App.URLFor],
// [Ctx.URL], and [Ctx.AbsoluteURL].
type URLOption func(*urlOptions)

// WithURLBase prepends an absolute base URL (scheme, host, and optional base
// path) to the generated route path.
func WithURLBase(baseURL string) URLOption {
	return func(o *urlOptions) {
		o.base = baseURL
	}
}

// WithURLVersion selects a specific API version when a named route is
// registered across multiple versions.
func WithURLVersion(version string) URLOption {
	return func(o *urlOptions) {
		o.version = strings.TrimSpace(version)
	}
}

// WithURLQuery merges query parameters into the generated URL.
func WithURLQuery(values url.Values) URLOption {
	return func(o *urlOptions) {
		if len(values) == 0 {
			return
		}
		if o.query == nil {
			o.query = make(url.Values, len(values))
		}
		for k, list := range values {
			for _, v := range list {
				o.query.Add(k, v)
			}
		}
	}
}

// WithURLQueryParam appends a single query parameter to the generated URL.
func WithURLQueryParam(key, value string) URLOption {
	return func(o *urlOptions) {
		if o.query == nil {
			o.query = make(url.Values)
		}
		o.query.Add(key, value)
	}
}

// WithURLFragment sets the URL fragment (escaped safely without leading "#").
func WithURLFragment(fragment string) URLOption {
	return func(o *urlOptions) {
		o.fragment = strings.TrimPrefix(fragment, "#")
	}
}

// URL generates a safely escaped URL for the named route using params to fill
// path parameters and wildcards. Spaces, Unicode, and reserved characters are
// percent-escaped, and any typed path constraints attached to the route are
// validated before returning.
//
// To preserve clean HTTP round-trips and prevent path traversal, single-segment
// parameters containing "/" and any "." or ".." path segments (in either single
// parameters or wildcards) are rejected with [ErrInvalidRouteParam].
//
// Routes registered through modules and URI-versioned paths are indexed during
// [App.Init]. Routes registered directly on [App.Router] are available
// immediately.
func (a *App) URL(name string, params map[string]string, opts ...URLOption) (string, error) {
	defaultVer := ""
	if a.versioning != nil {
		defaultVer = a.versioning.DefaultVersion
	}
	return a.tree.buildURL(name, params, defaultVer, opts...)
}

// MustURL behaves like [App.URL] and panics on error.
func (a *App) MustURL(name string, params map[string]string, opts ...URLOption) string {
	u, err := a.URL(name, params, opts...)
	if err != nil {
		panic(err)
	}
	return u
}

// URLFor generates an absolute URL for the named route using r.TLS (for
// "https" vs "http") and r.Host (unless overridden by [WithURLBase]). It does
// not trust unverified r.URL.Scheme values or forwarded proxy headers.
func (a *App) URLFor(r *http.Request, name string, params map[string]string, opts ...URLOption) (string, error) {
	if r != nil && r.Host != "" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		prefixed := make([]URLOption, 0, len(opts)+1)
		prefixed = append(prefixed, WithURLBase(scheme+"://"+r.Host))
		prefixed = append(prefixed, opts...)
		return a.URL(name, params, prefixed...)
	}
	return a.URL(name, params, opts...)
}

// URL generates a safely escaped URL for a named route from within a handler.
func (c *Ctx) URL(name string, params map[string]string, opts ...URLOption) (string, error) {
	if c == nil {
		return "", fmt.Errorf("%w: %q", ErrRouteNotFound, name)
	}
	if app, err := Resolve[*App](c.Container()); err == nil && app != nil {
		return app.URL(name, params, opts...)
	}
	if c.route != nil && c.route.tree != nil {
		return c.route.tree.buildURL(name, params, "", opts...)
	}
	return "", fmt.Errorf("%w: %q", ErrRouteNotFound, name)
}

// AbsoluteURL generates an absolute URL for a named route using the current
// request's scheme and Host (unless overridden by [WithURLBase]). It does not
// trust forwarded proxy headers.
func (c *Ctx) AbsoluteURL(name string, params map[string]string, opts ...URLOption) (string, error) {
	if c == nil {
		return "", fmt.Errorf("%w: %q", ErrRouteNotFound, name)
	}
	rm := RouteMatch{ctx: c}
	if host := strings.TrimSpace(rm.Host()); host != "" {
		prefixed := make([]URLOption, 0, len(opts)+1)
		prefixed = append(prefixed, WithURLBase(rm.Scheme()+"://"+host))
		prefixed = append(prefixed, opts...)
		return c.URL(name, params, prefixed...)
	}
	return c.URL(name, params, opts...)
}

func (t *routeTree) buildURL(name string, params map[string]string, defaultVersion string, opts ...URLOption) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("%w: empty route name", ErrRouteNotFound)
	}
	var cfg urlOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	entry, err := t.lookupNamed(name, cfg.version, defaultVersion)
	if err != nil {
		return "", err
	}

	pathStr, err := buildEscapedRoutePath(entry, params)
	if err != nil {
		return "", err
	}

	var sb strings.Builder
	if cfg.base != "" {
		base, err := parseSafeBaseURL(cfg.base)
		if err != nil {
			return "", err
		}
		sb.WriteString(base.Scheme)
		sb.WriteString("://")
		if base.User != nil {
			sb.WriteString(base.User.String())
			sb.WriteByte('@')
		}
		sb.WriteString(base.Host)
		basePath := strings.TrimRight(base.EscapedPath(), "/")
		if basePath != "" {
			sb.WriteString(basePath)
		}
	}
	sb.WriteString(pathStr)

	if len(cfg.query) > 0 {
		sb.WriteByte('?')
		sb.WriteString(cfg.query.Encode())
	}
	if cfg.fragment != "" {
		sb.WriteByte('#')
		sb.WriteString((&url.URL{Fragment: cfg.fragment}).EscapedFragment())
	}
	return sb.String(), nil
}

func parseSafeBaseURL(raw string) (*url.URL, error) {
	if strings.ContainsAny(raw, "\r\n\x00") {
		return nil, fmt.Errorf("%w: base URL contains control characters", ErrInvalidURLBase)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("%w: %q must include scheme and host", ErrInvalidURLBase, raw)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%w: %q must not include query or fragment", ErrInvalidURLBase, raw)
	}
	return u, nil
}

func buildEscapedRoutePath(entry *routeEntry, params map[string]string) (string, error) {
	segs := splitPath(entry.info.Path)
	if len(segs) == 0 {
		return "/", nil
	}
	var parts []string
	paramOrdinal := 0
	for _, seg := range segs {
		if strings.HasPrefix(seg, "*") {
			name := strings.TrimPrefix(seg, "*")
			if name == "" {
				name = "filepath"
			}
			val := params[name]
			if val != "" {
				escaped, err := escapeWildcardPath(name, val, entry.info.Name)
				if err != nil {
					return "", err
				}
				if escaped != "" {
					parts = append(parts, escaped)
				}
			}
			break
		}
		if name, _, ok := parseParamSpec(seg); ok {
			val, exists := params[name]
			if !exists || val == "" {
				return "", fmt.Errorf("%w: %q for route %q", ErrMissingRouteParam, name, entry.info.Name)
			}
			if val == "." || val == ".." {
				return "", fmt.Errorf("%w: %q must not be a dot segment %q for route %q",
					ErrInvalidRouteParam, name, val, entry.info.Name)
			}
			if strings.Contains(val, "/") {
				return "", fmt.Errorf("%w: %q must not contain '/' in a single-segment parameter for route %q",
					ErrInvalidRouteParam, name, entry.info.Name)
			}
			if c := entry.constraintFor(paramOrdinal, name); c.constraint != nil {
				if !c.match(val) {
					return "", fmt.Errorf("%w: %q value %q does not satisfy constraint %q for route %q",
						ErrInvalidRouteParam, name, val, c.label, entry.info.Name)
				}
			}
			parts = append(parts, url.PathEscape(val))
			paramOrdinal++
			continue
		}
		parts = append(parts, url.PathEscape(seg))
	}
	if len(parts) == 0 {
		return "/", nil
	}
	return "/" + strings.Join(parts, "/"), nil
}

// escapeWildcardPath escapes each slash-separated segment of a wildcard path
// value while preserving segment separators and rejecting "." and ".." segments.
func escapeWildcardPath(paramName, s, routeName string) (string, error) {
	s = strings.TrimLeft(s, "/")
	if s == "" {
		return "", nil
	}
	rawSegs := strings.Split(s, "/")
	out := make([]string, len(rawSegs))
	for i, seg := range rawSegs {
		if seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: wildcard %q must not contain dot segment %q for route %q",
				ErrInvalidRouteParam, paramName, seg, routeName)
		}
		out[i] = url.PathEscape(seg)
	}
	return strings.Join(out, "/"), nil
}
