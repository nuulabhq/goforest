package customtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/nuulabhq/goforest/mcp/toolhub"
)

// ScriptRunner executes script tools; *codemode.Runtime implements it.
type ScriptRunner interface {
	RunWithArgs(ctx context.Context, code string, args json.RawMessage, opts toolhub.RunOptions) (*toolhub.RunResult, error)
}

// Options configure the provider's execution guardrails.
type Options struct {
	// Name is the hub namespace. Default "custom".
	Name string
	// AllowedEnv lists environment variables HTTP templates may read via
	// {{env.NAME}}. Empty means none, so a model-authored tool can't exfiltrate
	// server secrets.
	AllowedEnv []string
	// AllowedHosts, when non-empty, restricts HTTP tools to these hosts
	// (exact match, or "*.example.com" for subdomains).
	AllowedHosts []string
	// AllowPrivateNetwork permits HTTP tools to reach loopback, private and
	// link-local addresses. Off by default to prevent SSRF into your network.
	AllowPrivateNetwork bool
	// MaxResponseBytes caps HTTP response bodies. Default 1 MiB.
	MaxResponseBytes int64
	// MaxDepth bounds script tools calling other custom tools. Default 4.
	MaxDepth int
	// HTTPClient overrides the client used for HTTP tools (tests). When set,
	// network guardrails are the caller's responsibility.
	HTTPClient *http.Client
}

// Provider serves a Store's definitions as hub tools.
type Provider struct {
	store   *Store
	opts    Options
	client  *http.Client
	scripts ScriptRunner
}

var _ toolhub.Provider = (*Provider)(nil)

// NewProvider creates a provider for store.
func NewProvider(store *Store, opts Options) *Provider {
	if opts.Name == "" {
		opts.Name = "custom"
	}
	if opts.MaxResponseBytes <= 0 {
		opts.MaxResponseBytes = 1 << 20
	}
	if opts.MaxDepth <= 0 {
		opts.MaxDepth = 4
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Transport: guardedTransport(opts.AllowPrivateNetwork)}
	}
	return &Provider{store: store, opts: opts, client: client}
}

// SetScriptRunner enables script tools. Call it once the hub (and the code-mode
// runtime built on it) exists; script tools fail until then.
func (p *Provider) SetScriptRunner(r ScriptRunner) { p.scripts = r }

// Store returns the backing store.
func (p *Provider) Store() *Store { return p.store }

// Name implements toolhub.Provider.
func (p *Provider) Name() string { return p.opts.Name }

// Tools implements toolhub.Provider.
func (p *Provider) Tools(context.Context) ([]toolhub.ProviderTool, error) {
	defs := p.store.List()
	out := make([]toolhub.ProviderTool, len(defs))
	for i, d := range defs {
		out[i] = toolhub.ProviderTool{
			Name:        d.Name,
			Description: d.Description,
			InputSchema: d.InputSchema,
			ReadOnly:    d.ReadOnly,
			Destructive: d.Destructive,
		}
	}
	return out, nil
}

type depthKey struct{}

// Call implements toolhub.Provider.
func (p *Provider) Call(ctx context.Context, tool string, args json.RawMessage) (json.RawMessage, error) {
	d, err := p.store.Get(tool)
	if err != nil {
		return nil, fmt.Errorf("%w: %s%s%s", toolhub.ErrToolNotFound, p.opts.Name, toolhub.Separator, tool)
	}
	depth, _ := ctx.Value(depthKey{}).(int)
	if depth >= p.opts.MaxDepth {
		return nil, fmt.Errorf("customtools: %s: maximum tool nesting depth (%d) reached", tool, p.opts.MaxDepth)
	}
	ctx = context.WithValue(ctx, depthKey{}, depth+1)

	var decoded any = map[string]any{}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &decoded); err != nil {
			return nil, fmt.Errorf("customtools: %s: arguments must be JSON: %w", tool, err)
		}
	}
	switch d.Kind {
	case KindHTTP:
		return p.callHTTP(ctx, d, decoded)
	case KindScript:
		return p.callScript(ctx, d, args)
	}
	return nil, fmt.Errorf("customtools: %s: unknown kind %q", tool, d.Kind)
}

func (p *Provider) callScript(ctx context.Context, d Definition, args json.RawMessage) (json.RawMessage, error) {
	if p.scripts == nil {
		return nil, errors.New("customtools: script tools are not enabled on this server")
	}
	res, err := p.scripts.RunWithArgs(ctx, d.Script.Code, args, toolhub.RunOptions{TimeoutMs: d.Script.TimeoutMs})
	if err != nil {
		return nil, err
	}
	if res.Error != "" {
		return nil, fmt.Errorf("%s: %s", d.Name, res.Error)
	}
	return res.Result, nil
}

/* ───────────────────────── HTTP tools ───────────────────────── */

func (p *Provider) callHTTP(ctx context.Context, d Definition, args any) (json.RawMessage, error) {
	h := d.HTTP
	r := renderer{args: args, allowedEnv: p.opts.AllowedEnv}

	rawURL, err := r.text(h.URL, url.PathEscape)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("customtools: %s: bad url: %w", d.Name, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("customtools: %s: url must be http(s)", d.Name)
	}
	if !hostAllowed(u.Hostname(), p.opts.AllowedHosts) {
		return nil, fmt.Errorf("customtools: %s: host %q is not on the allow-list", d.Name, u.Hostname())
	}
	q := u.Query()
	for k, tmpl := range h.Query {
		v, err := r.text(tmpl, nil)
		if err != nil {
			return nil, err
		}
		if v != "" {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()

	var body io.Reader
	if len(h.Body) > 0 {
		var tmpl any
		if err := json.Unmarshal(h.Body, &tmpl); err != nil {
			return nil, err
		}
		rendered, err := r.value(tmpl)
		if err != nil {
			return nil, err
		}
		b, err := json.Marshal(rendered)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}

	timeout := 30 * time.Second
	if h.TimeoutMs > 0 {
		timeout = time.Duration(h.TimeoutMs) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, h.Method, u.String(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "forest-customtools")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, tmpl := range h.Headers {
		v, err := r.text(tmpl, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set(k, v)
	}

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("customtools: %s: %w", d.Name, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, p.opts.MaxResponseBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > p.opts.MaxResponseBytes {
		return nil, fmt.Errorf("customtools: %s: response exceeds %d bytes", d.Name, p.opts.MaxResponseBytes)
	}
	if resp.StatusCode >= 400 {
		snippet := strings.TrimSpace(string(data))
		if len(snippet) > 500 {
			snippet = snippet[:500] + "…"
		}
		return nil, fmt.Errorf("customtools: %s: HTTP %d: %s", d.Name, resp.StatusCode, snippet)
	}
	out := toolhub.TextToJSON(string(data))
	if len(h.Select) == 0 {
		return out, nil
	}
	var decoded any
	if err := json.Unmarshal(out, &decoded); err != nil {
		return out, nil
	}
	var projected any
	if len(h.Select) == 1 {
		projected = toolhub.Extract(decoded, h.Select[0])
	} else {
		m := make(map[string]any, len(h.Select))
		for _, path := range h.Select {
			m[path] = toolhub.Extract(decoded, path)
		}
		projected = m
	}
	return json.Marshal(projected)
}

type renderer struct {
	args       any
	allowedEnv []string
}

func (r renderer) lookup(path string) (any, error) {
	if name, ok := strings.CutPrefix(path, "env."); ok {
		if !slices.Contains(r.allowedEnv, name) {
			return nil, fmt.Errorf("customtools: environment variable %q is not on the allow-list", name)
		}
		return os.Getenv(name), nil
	}
	return toolhub.Extract(r.args, path), nil
}

// text renders a template string; escape (optional) is applied to argument values.
func (r renderer) text(tmpl string, escape func(string) string) (string, error) {
	var firstErr error
	out := placeholder.ReplaceAllStringFunc(tmpl, func(m string) string {
		path := placeholder.FindStringSubmatch(m)[1]
		v, err := r.lookup(path)
		if err != nil {
			firstErr = err
			return ""
		}
		s := stringOf(v)
		if escape != nil && !strings.HasPrefix(path, "env.") {
			s = escape(s)
		}
		return s
	})
	return out, firstErr
}

// value renders a decoded JSON template; exact-placeholder strings keep the argument's type.
func (r renderer) value(v any) (any, error) {
	switch t := v.(type) {
	case string:
		if m := placeholder.FindStringSubmatch(t); m != nil && m[0] == strings.TrimSpace(t) {
			return r.lookup(m[1])
		}
		return r.text(t, nil)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			rv, err := r.value(x)
			if err != nil {
				return nil, err
			}
			out[k] = rv
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			rv, err := r.value(x)
			if err != nil {
				return nil, err
			}
			out[i] = rv
		}
		return out, nil
	}
	return v, nil
}

func stringOf(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%f", t), "0"), ".")
	case bool:
		if t {
			return "true"
		}
		return "false"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func hostAllowed(host string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	host = strings.ToLower(host)
	for _, a := range allowed {
		a = strings.ToLower(a)
		if a == host || (strings.HasPrefix(a, "*.") && strings.HasSuffix(host, a[1:])) {
			return true
		}
	}
	return false
}

// guardedTransport refuses connections to non-public addresses at dial time,
// which also defeats DNS-rebinding tricks.
func guardedTransport(allowPrivate bool) http.RoundTripper {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	if !allowPrivate {
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil || !isPublic(ip) {
				return fmt.Errorf("customtools: refusing to connect to non-public address %s", host)
			}
			return nil
		}
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DialContext = dialer.DialContext
	t.Proxy = nil
	return t
}

func isPublic(ip net.IP) bool {
	return !(ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() ||
		// carrier-grade NAT 100.64.0.0/10 and the metadata-adjacent 0.0.0.0/8
		(ip.To4() != nil && (ip.To4()[0] == 100 && ip.To4()[1]&0xC0 == 64 || ip.To4()[0] == 0)))
}
