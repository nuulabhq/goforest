package forest

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"reflect"
	"strings"

	"golang.org/x/net/http/httpguts"
)

// TrustedProxyConfig configures how Forest validates forwarding headers
// (X-Forwarded-For, X-Real-IP, Forwarded, X-Forwarded-Proto, X-Forwarded-Host)
// against trusted reverse proxy networks.
//
// By default no proxies are trusted: Ctx.ClientIP returns the immediate socket
// peer address and forwarding headers are ignored.
type TrustedProxyConfig struct {
	// Networks lists trusted proxy CIDRs or single IP addresses
	// (for example "127.0.0.1/32", "10.0.0.0/8", "::1", "fd00::/8").
	// Invalid entries are reported as an error by App.Init, App.Bootstrap,
	// and managed listener startup methods, and fail closed (no proxies trusted).
	Networks []string

	// Prefixes lists pre-parsed trusted proxy prefixes. Merged with Networks.
	Prefixes []netip.Prefix

	// TrustUnixPeer allows requests arriving over a Unix domain socket
	// (such as from a local nginx or Envoy reverse proxy) to be treated as
	// arriving from a trusted proxy. Default false.
	TrustUnixPeer bool

	// Headers specifies which client-IP forwarding headers are inspected when
	// the peer is trusted, in priority order. Default when empty:
	// []string{"X-Forwarded-For"}.
	// Supported values (case-insensitive): "Forwarded", "X-Forwarded-For", "X-Real-IP".
	Headers []string

	// MaxTrustedHops limits how many trusted proxies are traversed when walking
	// X-Forwarded-For or Forwarded from right to left (counting the immediate
	// socket peer as hop 1). Zero walks all consecutive trusted proxy hops until
	// the first untrusted address.
	MaxTrustedHops int

	// TrustForwardedHost and TrustForwardedProto are independent opt-ins.
	// Enable only values that the trusted proxy overwrites.
	TrustForwardedHost  bool
	TrustForwardedProto bool
}

type forwardedHeaderKind uint8

const (
	forwardedHeaderXFF forwardedHeaderKind = iota + 1
	forwardedHeaderXRealIP
	forwardedHeaderRFC7239
)

type trustedProxyPolicy struct {
	prefixes              []netip.Prefix
	trustUnixPeer         bool
	headers               []forwardedHeaderKind
	maxTrustedHops        int
	trustHost, trustProto bool
}

var trustedProxyPolicyType = reflect.TypeOf((*trustedProxyPolicy)(nil))

// ParseTrustedProxies parses CIDR ranges and single IP addresses into normalized
// netip.Prefix values (unmapping IPv4-mapped IPv6 addresses to IPv4 prefixes).
func ParseTrustedProxies(cidrs ...string) ([]netip.Prefix, error) {
	if len(cidrs) == 0 {
		return nil, nil
	}
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, raw := range cidrs {
		p, err := parseProxyPrefix(raw)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

func parseProxyPrefix(raw string) (netip.Prefix, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Prefix{}, errors.New("forest: empty trusted proxy network")
	}
	if strings.Contains(s, "/") {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return netip.Prefix{}, fmt.Errorf("forest: invalid trusted proxy CIDR %q: %w", raw, err)
		}
		return normalizeProxyPrefix(p), nil
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("forest: invalid trusted proxy IP %q: %w", raw, err)
	}
	addr = addr.Unmap().WithZone("")
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

func normalizeProxyPrefix(p netip.Prefix) netip.Prefix {
	addr := p.Addr()
	if addr.Is4In6() && p.Bits() >= 96 {
		return netip.PrefixFrom(addr.Unmap(), p.Bits()-96).Masked()
	}
	if addr.Zone() != "" {
		p = netip.PrefixFrom(addr.WithZone(""), p.Bits())
	}
	return p.Masked()
}

func compileTrustedProxyPolicy(cfg TrustedProxyConfig) (*trustedProxyPolicy, error) {
	if cfg.MaxTrustedHops < 0 {
		return nil, fmt.Errorf("forest: TrustedProxyConfig.MaxTrustedHops cannot be negative (%d)", cfg.MaxTrustedHops)
	}
	prefixes := make([]netip.Prefix, 0, len(cfg.Networks)+len(cfg.Prefixes))
	for _, raw := range cfg.Networks {
		p, err := parseProxyPrefix(raw)
		if err != nil {
			return nil, err
		}
		prefixes = append(prefixes, p)
	}
	for _, p := range cfg.Prefixes {
		if !p.IsValid() {
			return nil, errors.New("forest: invalid netip.Prefix in TrustedProxyConfig.Prefixes")
		}
		prefixes = append(prefixes, normalizeProxyPrefix(p))
	}

	var headers []forwardedHeaderKind
	if len(cfg.Headers) == 0 {
		headers = []forwardedHeaderKind{forwardedHeaderXFF}
	} else {
		headers = make([]forwardedHeaderKind, 0, len(cfg.Headers))
		for _, h := range cfg.Headers {
			switch strings.ToLower(strings.TrimSpace(h)) {
			case "x-forwarded-for":
				headers = append(headers, forwardedHeaderXFF)
			case "x-real-ip":
				headers = append(headers, forwardedHeaderXRealIP)
			case "forwarded":
				headers = append(headers, forwardedHeaderRFC7239)
			default:
				return nil, fmt.Errorf("forest: unsupported trusted proxy header %q (supported: Forwarded, X-Forwarded-For, X-Real-IP)", h)
			}
		}
	}

	return &trustedProxyPolicy{
		prefixes:       prefixes,
		trustUnixPeer:  cfg.TrustUnixPeer,
		headers:        headers,
		maxTrustedHops: cfg.MaxTrustedHops, trustHost: cfg.TrustForwardedHost, trustProto: cfg.TrustForwardedProto,
	}, nil
}

// WithTrustedProxies trusts forwarding headers only when the immediate network
// peer falls within one of the given CIDR ranges or IP addresses.
//
// Example:
//
//	forest.WithTrustedProxies("127.0.0.1/32", "10.0.0.0/8", "::1")
func WithTrustedProxies(cidrs ...string) Option {
	return WithTrustedProxyConfig(TrustedProxyConfig{Networks: cidrs})
}

// WithTrustedProxyConfig configures trusted reverse proxy networks, Unix socket
// proxy trust, forwarding header priority, and hop limits for Ctx.ClientIP,
// Ctx.ForwardedClientIP, Ctx.IsTrustedProxy, Ctx.ClientScheme, and Ctx.ClientHost.
func WithTrustedProxyConfig(cfg TrustedProxyConfig) Option {
	return func(a *App) {
		policy, err := compileTrustedProxyPolicy(cfg)
		if err != nil {
			a.proxyPolicy = nil
			a.proxyConfigErr = err
			a.storeProxyPolicy(nil)
			return
		}
		a.proxyPolicy = policy
		a.proxyConfigErr = nil
		a.storeProxyPolicy(policy)
	}
}

func (a *App) storeProxyPolicy(p *trustedProxyPolicy) {
	if a.container == nil {
		return
	}
	root := a.container.base()
	root.mu.Lock()
	if p == nil {
		delete(root.instances, trustedProxyPolicyType)
	} else {
		root.instances[trustedProxyPolicyType] = p
	}
	root.mu.Unlock()
}

func (p *trustedProxyPolicy) trustsIP(addr netip.Addr) bool {
	if p == nil || !addr.IsValid() || len(p.prefixes) == 0 {
		return false
	}
	addr = addr.Unmap().WithZone("")
	for _, prefix := range p.prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func (c *Ctx) proxyPolicy() *trustedProxyPolicy {
	var cont *Container
	if !c.scoped || c.resolved.Load() {
		cont = c.container
	} else {
		c.directMu.Lock()
		cont = c.container
		c.directMu.Unlock()
	}
	if cont == nil {
		return nil
	}
	root := cont.base()
	for root.parent != nil {
		root = root.parent
	}
	root.mu.RLock()
	v := root.instances[trustedProxyPolicyType]
	root.mu.RUnlock()
	if p, ok := v.(*trustedProxyPolicy); ok {
		return p
	}
	return nil
}

// PeerAddr returns the raw immediate network peer address (for example
// "10.0.0.1:54321" on TCP, or "@" / "" on a Unix domain socket).
func (c *Ctx) PeerAddr() string {
	if b := c.unbuilt(); b != nil {
		if b.RemoteAddr != nil {
			return b.RemoteAddr.String()
		}
		return ""
	}
	if r := c.httpRequest(); r != nil {
		return r.RemoteAddr
	}
	return ""
}

func (c *Ctx) isUnixPeer() bool {
	if b := c.unbuilt(); b != nil {
		if b.RemoteAddr != nil && isUnixNetwork(b.RemoteAddr.Network()) {
			return true
		}
		if b.Context != nil {
			if la, ok := b.Context.Value(http.LocalAddrContextKey).(net.Addr); ok && isUnixNetwork(la.Network()) {
				return true
			}
		}
		return false
	}
	r := c.httpRequest()
	if r == nil {
		return false
	}
	if r.RemoteAddr == "@" {
		return true
	}
	if la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && isUnixNetwork(la.Network()) {
		return true
	}
	return false
}

func isUnixNetwork(network string) bool {
	return network == "unix" || network == "unixpacket" || network == "unixgram"
}

func (c *Ctx) peerIPAddr() (addr netip.Addr, fallback string, unixPeer bool) {
	if c.isUnixPeer() {
		return netip.Addr{}, "", true
	}
	remote := strings.TrimSpace(c.PeerAddr())
	if remote == "" {
		return netip.Addr{}, "", false
	}
	host := remote
	if h, _, err := net.SplitHostPort(remote); err == nil {
		host = h
	}
	if parsed, ok := parseNormalizedIP(host); ok {
		return parsed, parsed.String(), false
	}
	return netip.Addr{}, host, false
}

// PeerIP returns the immediate socket peer's IP address without port, normalized
// to canonical IPv4/IPv6 form. Returns "" for non-IP peers such as Unix sockets.
// It never reads client-supplied forwarding headers.
func (c *Ctx) PeerIP() string {
	_, ip, _ := c.peerIPAddr()
	return ip
}

// IsTrustedProxy reports whether the immediate network peer is trusted by the
// application's TrustedProxyConfig.
func (c *Ctx) IsTrustedProxy() bool {
	policy := c.proxyPolicy()
	if policy == nil {
		return false
	}
	peerAddr, _, unixPeer := c.peerIPAddr()
	if unixPeer {
		return policy.trustUnixPeer
	}
	return policy.trustsIP(peerAddr)
}

// ForwardedClientIP resolves the client IP from configured forwarding headers
// if and only if the immediate network peer is a trusted proxy. Returns "" when
// no trusted proxy policy matches the peer or no valid forwarded IP is present.
func (c *Ctx) ForwardedClientIP() string {
	policy := c.proxyPolicy()
	if policy == nil {
		return ""
	}
	peerAddr, _, unixPeer := c.peerIPAddr()
	if unixPeer {
		if !policy.trustUnixPeer {
			return ""
		}
	} else if !policy.trustsIP(peerAddr) {
		return ""
	}
	return c.forwarded(policy).forVal
}

func (c *Ctx) clientIP() string {
	policy := c.proxyPolicy()
	peerAddr, peerStr, unixPeer := c.peerIPAddr()
	if policy != nil {
		trusted := (unixPeer && policy.trustUnixPeer) || (!unixPeer && policy.trustsIP(peerAddr))
		if trusted {
			if fwd := c.forwarded(policy).forVal; fwd != "" {
				return fwd
			}
		}
	}
	return peerStr
}

// ClientScheme returns the transport scheme unless a trusted proxy is
// explicitly configured to supply the original scheme.
func (c *Ctx) ClientScheme() string {
	if p := c.proxyPolicy(); p != nil && p.trustProto && c.IsTrustedProxy() {
		if v := c.forwarded(p).proto; v != "" {
			return v
		}
	}
	if c.isTLS() {
		return "https"
	}
	return "http"
}

// ClientHost returns Host by default. TrustForwardedHost enables proxy
// resolution. Applications must still enforce their allowed public hostnames.
func (c *Ctx) ClientHost() string {
	if p := c.proxyPolicy(); p != nil && p.trustHost && c.IsTrustedProxy() {
		if v := c.forwarded(p).host; v != "" {
			return v
		}
	}
	if b := c.unbuilt(); b != nil {
		return b.Host
	}
	if r := c.httpRequest(); r != nil {
		return r.Host
	}
	return ""
}

func (c *Ctx) isTLS() bool {
	if b := c.unbuilt(); b != nil {
		return false // fastengine buffered path only runs on plain connections
	}
	if r := c.httpRequest(); r != nil {
		return r.TLS != nil
	}
	return false
}

func (c *Ctx) headerValues(key string) []string {
	if b := c.unbuilt(); b != nil {
		return b.headerValues(key)
	}
	if r := c.httpRequest(); r != nil {
		return r.Header.Values(key)
	}
	return nil
}

// Select the first *present* source. Malformed input must never cause a
// fallback to a lower-priority header that the proxy might not manage.
func (c *Ctx) forwarded(p *trustedProxyPolicy) forwardedElement {
	for _, kind := range p.headers {
		switch kind {
		case forwardedHeaderRFC7239:
			if lines := c.headerValues("Forwarded"); len(lines) > 0 {
				return walkForwardedChain(parseForwardedElements(lines), p)
			}
		case forwardedHeaderXFF, forwardedHeaderXRealIP:
			name := "X-Forwarded-For"
			if kind == forwardedHeaderXRealIP {
				name = "X-Real-IP"
			}
			lines := c.headerValues(name)
			if len(lines) == 0 {
				continue
			}
			var chain []forwardedElement
			for _, line := range lines {
				for raw := range strings.SplitSeq(line, ",") {
					chain = append(chain, forwardedElement{forVal: raw})
				}
			}
			if kind == forwardedHeaderXRealIP && len(chain) != 1 {
				return forwardedElement{}
			}
			result := walkForwardedChain(chain, p)
			if result.forVal != "" {
				if p.trustHost {
					result.host = validForwardedHost(c.lastForwardedValue("X-Forwarded-Host"))
				}
				if p.trustProto {
					result.proto = normalizeScheme(c.lastForwardedValue("X-Forwarded-Proto"))
				}
			}
			return result
		}
	}
	return forwardedElement{}
}

func (c *Ctx) lastForwardedValue(name string) string {
	lines := c.headerValues(name)
	if len(lines) == 0 {
		return ""
	}
	line := lines[len(lines)-1]
	return strings.TrimSpace(line[strings.LastIndexByte(line, ',')+1:])
}

func validForwardedHost(s string) string {
	if s != "" && httpguts.ValidHostHeader(s) && !strings.ContainsAny(s, ",@") {
		return s
	}
	return ""
}

// Walk from the socket peer (hop 1) up to the first untrusted address.
// Only consult metadata from elements inside that same trust boundary.
func walkForwardedChain(chain []forwardedElement, p *trustedProxyPolicy) forwardedElement {
	var resolved forwardedElement
	for i := len(chain) - 1; i >= 0; i-- {
		el := chain[i]
		addr, ok := parseForwardedIP(el.forVal)
		if !ok {
			break
		}
		resolved.forVal = addr.String()
		if resolved.proto == "" && p.trustProto {
			resolved.proto = normalizeScheme(el.proto)
		}
		if resolved.host == "" && p.trustHost {
			resolved.host = validForwardedHost(el.host)
		}
		if (p.maxTrustedHops > 0 && len(chain)-i >= p.maxTrustedHops) || !p.trustsIP(addr) {
			break
		}
	}
	return resolved
}

func normalizeScheme(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "https":
		return "https"
	case "http":
		return "http"
	default:
		return ""
	}
}

func parseForwardedIP(raw string) (netip.Addr, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Addr{}, false
	}
	// Strip optional brackets for IPv6 without port (e.g. "[2001:db8::1]")
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = s[1 : len(s)-1]
	}
	if addr, ok := parseNormalizedIP(s); ok {
		return addr, true
	}
	// Handle ip:port or [ipv6]:port
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap().WithZone(""), true
	}
	return netip.Addr{}, false
}

func parseNormalizedIP(s string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap().WithZone(""), true
}

type forwardedElement struct {
	forVal string
	proto  string
	host   string
}

func parseForwardedElements(lines []string) []forwardedElement {
	var out []forwardedElement
	for _, line := range lines {
		elements := splitOutsideQuotes(line, ',')
		if len(elements) == 0 {
			return nil
		}
		for _, raw := range elements {
			var el forwardedElement
			seen := make(map[string]bool)
			params := splitOutsideQuotes(raw, ';')
			if len(params) == 0 {
				return nil
			}
			for _, param := range params {
				k, v, ok := strings.Cut(param, "=")
				k = strings.ToLower(strings.TrimSpace(k))
				if !ok || !httpguts.ValidHeaderFieldName(k) || seen[k] {
					return nil
				}
				seen[k] = true
				v, ok = forwardedValue(strings.TrimSpace(v))
				if !ok {
					return nil
				}
				switch k {
				case "for":
					el.forVal = v
				case "proto":
					el.proto = v
				case "host":
					el.host = v
				}
			}
			out = append(out, el)
		}
	}
	return out
}

func splitOutsideQuotes(s string, sep byte) []string {
	var parts []string
	start := 0
	inQuotes := false
	escaped := false
	for i := range len(s) {
		ch := s[i]
		if escaped {
			escaped = false
			continue
		}
		if inQuotes {
			if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inQuotes = false
			}
			continue
		}
		if ch == '"' {
			inQuotes = true
		} else if ch == sep {
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	if inQuotes || escaped {
		return nil
	}
	parts = append(parts, s[start:])
	return parts
}

// RFC 7239 parameters are tokens or quoted strings with HTTP quoted pairs.
func forwardedValue(v string) (string, bool) {
	if len(v) < 2 || v[0] != '"' || v[len(v)-1] != '"' {
		return v, httpguts.ValidHeaderFieldName(v)
	}
	if !httpguts.ValidHeaderFieldValue(v) {
		return "", false
	}
	v = v[1 : len(v)-1]
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		switch v[i] {
		case '"':
			return "", false
		case '\\':
			i++
			if i == len(v) {
				return "", false
			}
		}
		b.WriteByte(v[i])
	}
	return b.String(), true
}
