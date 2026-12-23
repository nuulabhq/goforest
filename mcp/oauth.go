package mcp

import (
	"context"
	"crypto/subtle"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// OAuthConfig configures an MCP server as an OAuth 2.1 Resource Server with
// RFC 9728 Protected Resource Metadata discovery and Bearer token verification.
type OAuthConfig struct {
	// Resource is the canonical URL of this protected MCP resource
	// (e.g., "https://api.example.com/mcp"). Required for RFC 9728 metadata.
	Resource string
	// ResourceName is an optional human-readable name for the protected resource.
	ResourceName string
	// AuthorizationServers lists trusted OAuth 2.1 authorization server issuer URLs.
	AuthorizationServers []string
	// ScopesSupported lists the OAuth scopes supported by this MCP server.
	ScopesSupported []string
	// RequiredScopes are baseline scopes required on every HTTP request to the MCP endpoint.
	// Per-tool / per-resource scopes can be layered on top via mcp.Scopes(...).
	RequiredScopes []string
	// BearerMethodsSupported defaults to ["header"].
	BearerMethodsSupported []string
	// ResourceDocumentation is an optional URL to developer documentation.
	ResourceDocumentation string
	// ResourceMetadataURL overrides the metadata URL advertised in WWW-Authenticate challenges.
	// When empty, it is derived from Resource (or the incoming request host + MetadataPath).
	ResourceMetadataURL string
	// Verifier validates incoming bearer tokens and returns TokenInfo (UserID, Scopes, Expiration).
	Verifier TokenVerifier
	// AllowMissingExpiration relaxes the strict requirement that TokenInfo.Expiration be non-zero.
	AllowMissingExpiration bool
	// ClockSkew allows small clock drift when checking TokenInfo.Expiration.
	ClockSkew time.Duration
}

// MetadataPath returns the RFC 9728 well-known metadata path for an MCP endpoint
// (for example, "/mcp" -> "/.well-known/oauth-protected-resource/mcp").
func MetadataPath(mcpEndpoint string) string {
	clean := strings.TrimSpace(mcpEndpoint)
	if clean == "" || clean == "/" {
		return "/.well-known/oauth-protected-resource"
	}
	if !strings.HasPrefix(clean, "/") {
		clean = "/" + clean
	}
	clean = strings.TrimRight(clean, "/")
	return "/.well-known/oauth-protected-resource" + clean
}

// ProtectedResourceMetadata builds the RFC 9728 metadata document from cfg.
func (cfg OAuthConfig) ProtectedResourceMetadata() *oauthex.ProtectedResourceMetadata {
	methods := cfg.BearerMethodsSupported
	if len(methods) == 0 {
		methods = []string{"header"}
	}
	return &oauthex.ProtectedResourceMetadata{
		Resource:               cfg.Resource,
		ResourceName:           cfg.ResourceName,
		AuthorizationServers:   append([]string(nil), cfg.AuthorizationServers...),
		ScopesSupported:        append([]string(nil), cfg.ScopesSupported...),
		BearerMethodsSupported: append([]string(nil), methods...),
		ResourceDocumentation:  cfg.ResourceDocumentation,
	}
}

// ResolvedMetadataURL returns the full RFC 9728 metadata URL advertised in WWW-Authenticate.
func (cfg OAuthConfig) ResolvedMetadataURL(endpoint string) string {
	if cfg.ResourceMetadataURL != "" {
		return cfg.ResourceMetadataURL
	}
	if cfg.Resource != "" {
		if u, err := url.Parse(cfg.Resource); err == nil && u.Scheme != "" && u.Host != "" {
			path := endpoint
			if path == "" {
				path = u.Path
			}
			return u.Scheme + "://" + u.Host + MetadataPath(path)
		}
	}
	return MetadataPath(endpoint)
}

// ProtectedResourceMetadataHandler serves the RFC 9728 JSON metadata document.
func ProtectedResourceMetadataHandler(cfg OAuthConfig) http.Handler {
	return sdkauth.ProtectedResourceMetadataHandler(cfg.ProtectedResourceMetadata())
}

// OAuthMiddleware returns an HTTP middleware enforcing OAuth 2.1 Bearer token
// verification with RFC 9728 WWW-Authenticate challenges.
func OAuthMiddleware(cfg OAuthConfig, endpoint string) func(http.Handler) http.Handler {
	if cfg.Verifier == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	return sdkauth.RequireBearerToken(cfg.Verifier, &sdkauth.RequireBearerTokenOptions{
		ResourceMetadataURL:    cfg.ResolvedMetadataURL(endpoint),
		Scopes:                 cfg.RequiredScopes,
		AllowMissingExpiration: cfg.AllowMissingExpiration,
		ClockSkew:              cfg.ClockSkew,
	})
}

// StaticTokensVerifier builds a TokenVerifier backed by a map of bearer tokens
// to TokenInfo values (useful for API tokens, local dev, and tests). Comparisons
// use constant-time equality.
func StaticTokensVerifier(tokens map[string]TokenInfo) TokenVerifier {
	type entry struct {
		token []byte
		info  TokenInfo
	}
	entries := make([]entry, 0, len(tokens))
	for tok, info := range tokens {
		cp := info
		cp.Scopes = append([]string(nil), info.Scopes...)
		if cp.Expiration.IsZero() {
			cp.Expiration = time.Now().Add(24 * time.Hour)
		}
		entries = append(entries, entry{token: []byte(tok), info: cp})
	}
	return func(_ context.Context, token string, _ *http.Request) (*TokenInfo, error) {
		got := []byte(token)
		for _, e := range entries {
			if subtle.ConstantTimeCompare(got, e.token) == 1 {
				cp := e.info
				cp.Scopes = append([]string(nil), e.info.Scopes...)
				return &cp, nil
			}
		}
		return nil, sdkauth.ErrInvalidToken
	}
}

// OriginCheckMiddleware guards Streamable HTTP MCP endpoints against DNS rebinding
// and unauthorized cross-origin browser calls.
//
//   - If allowedHosts is non-empty, the HTTP Host header (hostname without port,
//     or full host:port) must match one of the entries.
//   - If a request includes an Origin header (browser clients), it must match
//     allowedOrigins (or "*" wildcard). Non-browser MCP clients (CLIs, IDE agents,
//     server-to-server connectors) that omit Origin are allowed through.
func OriginCheckMiddleware(allowedOrigins, allowedHosts []string) func(http.Handler) http.Handler {
	originSet := make(map[string]bool, len(allowedOrigins))
	allowAllOrigins := false
	for _, o := range allowedOrigins {
		o = strings.TrimSpace(strings.TrimRight(o, "/"))
		if o == "*" {
			allowAllOrigins = true
		} else if o != "" {
			originSet[strings.ToLower(o)] = true
		}
	}

	hostSet := make(map[string]bool, len(allowedHosts))
	for _, h := range allowedHosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" {
			hostSet[h] = true
		}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(hostSet) > 0 {
				rawHost := strings.ToLower(strings.TrimSpace(r.Host))
				hostname := rawHost
				if h, _, err := net.SplitHostPort(rawHost); err == nil {
					hostname = h
				}
				if !hostSet[rawHost] && !hostSet[hostname] {
					http.Error(w, `{"error":"forbidden host"}`, http.StatusForbidden)
					return
				}
			}

			if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && len(allowedOrigins) > 0 && !allowAllOrigins {
				norm := strings.ToLower(strings.TrimRight(origin, "/"))
				if !originSet[norm] {
					http.Error(w, `{"error":"forbidden origin"}`, http.StatusForbidden)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
