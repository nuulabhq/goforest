package workflowkit

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Tenant tokens let an end user's browser call the kit API directly, scoped
// to one tenant, without ever seeing the API key. Mint them on your server
// (POST /api/workflow-kit/tokens with the API key, or Kit.MintToken) and hand
// them to the browser component.
//
// Format: "gfwk_" + base64url(JSON claims) + "." + base64url(HMAC-SHA256).
// The signature covers the "gfwk_<claims>" prefix.
const TokenPrefix = "gfwk_"

// Token scopes.
const (
	ScopeRead  = "read"  // actions, workflows, runs, live updates
	ScopeWrite = "write" // create, update, delete, enable workflows
	ScopeRun   = "run"   // send events, manual and test runs, cancel, retry
)

// AllScopes is the default scope set of a minted token.
var AllScopes = []string{ScopeRead, ScopeWrite, ScopeRun}

// Token lifetimes.
const (
	DefaultTokenTTL = time.Hour
	MaxTokenTTL     = 24 * time.Hour
)

var (
	// ErrInvalidToken means the token is malformed, forged or expired.
	ErrInvalidToken = errors.New("workflowkit: invalid tenant token")
	// ErrForbidden means the caller may not act on that tenant or scope.
	ErrForbidden = errors.New("workflowkit: forbidden")
)

var tenantPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.@-]{0,127}$`)

// ValidTenantID reports whether id is an acceptable tenant id: 1-128
// characters of letters, digits, '_', '.', '@' and '-', not starting with a
// symbol, and no "..".
func ValidTenantID(id string) bool {
	return tenantPattern.MatchString(id) && !strings.Contains(id, "..")
}

// Claims are the contents of a tenant token.
type Claims struct {
	Tenant    string   `json:"t"`
	Scopes    []string `json:"scp"`
	ExpiresAt int64    `json:"exp"` // unix seconds
	IssuedAt  int64    `json:"iat"`
	// Subject optionally identifies the end user (for audit; not enforced).
	Subject string `json:"sub,omitempty"`
}

// Has reports whether the claims include scope.
func (c *Claims) Has(scope string) bool {
	for _, s := range c.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// TokenRequest is the body of POST /tokens.
type TokenRequest struct {
	TenantID   string   `json:"tenant_id"`
	TTLSeconds int      `json:"ttl_seconds,omitempty"`
	Scopes     []string `json:"scopes,omitempty"`
	Subject    string   `json:"subject,omitempty"`
}

// TokenResponse is the result of minting a token.
type TokenResponse struct {
	Token     string    `json:"token"`
	TenantID  string    `json:"tenant_id"`
	Scopes    []string  `json:"scopes"`
	ExpiresAt time.Time `json:"expires_at"`
}

// tokenSigner signs and verifies tenant tokens.
type tokenSigner struct {
	secret []byte
	now    func() time.Time
}

func (s *tokenSigner) mint(req TokenRequest) (*TokenResponse, error) {
	if !ValidTenantID(req.TenantID) {
		return nil, fmt.Errorf("%w: invalid tenant_id", ErrValidation)
	}
	ttl := time.Duration(req.TTLSeconds) * time.Second
	if ttl <= 0 {
		ttl = DefaultTokenTTL
	}
	if ttl > MaxTokenTTL {
		return nil, fmt.Errorf("%w: ttl_seconds can be at most %d", ErrValidation, int(MaxTokenTTL/time.Second))
	}
	scopes := req.Scopes
	if len(scopes) == 0 {
		scopes = AllScopes
	}
	for _, sc := range scopes {
		if sc != ScopeRead && sc != ScopeWrite && sc != ScopeRun {
			return nil, fmt.Errorf("%w: unknown scope %q (read, write, run)", ErrValidation, sc)
		}
	}
	now := s.now()
	c := Claims{Tenant: req.TenantID, Scopes: scopes, IssuedAt: now.Unix(), ExpiresAt: now.Add(ttl).Unix(), Subject: req.Subject}
	body, _ := json.Marshal(c)
	head := TokenPrefix + base64.RawURLEncoding.EncodeToString(body)
	tok := head + "." + base64.RawURLEncoding.EncodeToString(s.sign(head))
	return &TokenResponse{Token: tok, TenantID: c.Tenant, Scopes: scopes, ExpiresAt: time.Unix(c.ExpiresAt, 0).UTC()}, nil
}

func (s *tokenSigner) sign(head string) []byte {
	m := hmac.New(sha256.New, s.secret)
	m.Write([]byte("forest-workflow-kit-token\x00"))
	m.Write([]byte(head))
	return m.Sum(nil)
}

func (s *tokenSigner) verify(tok string) (*Claims, error) {
	if !strings.HasPrefix(tok, TokenPrefix) || len(tok) > 4096 {
		return nil, ErrInvalidToken
	}
	head, sigPart, ok := strings.Cut(tok, ".")
	if !ok {
		return nil, ErrInvalidToken
	}
	sig, err := base64.RawURLEncoding.DecodeString(sigPart)
	if err != nil || !hmac.Equal(sig, s.sign(head)) {
		return nil, ErrInvalidToken
	}
	body, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(head, TokenPrefix))
	if err != nil {
		return nil, ErrInvalidToken
	}
	var c Claims
	if err := json.Unmarshal(body, &c); err != nil || !ValidTenantID(c.Tenant) {
		return nil, ErrInvalidToken
	}
	if s.now().Unix() >= c.ExpiresAt {
		return nil, fmt.Errorf("%w: expired", ErrInvalidToken)
	}
	return &c, nil
}

// IsTenantToken reports whether a credential looks like a tenant token (it
// may still be invalid).
func IsTenantToken(credential string) bool {
	return strings.HasPrefix(credential, TokenPrefix)
}

type claimsKey struct{}

// WithClaims returns ctx carrying verified tenant-token claims.
func WithClaims(ctx context.Context, c *Claims) context.Context {
	return context.WithValue(ctx, claimsKey{}, c)
}

// ClaimsFrom returns the tenant-token claims of a request context, or nil
// for a request authenticated with the API key (or a console session).
func ClaimsFrom(ctx context.Context) *Claims {
	c, _ := ctx.Value(claimsKey{}).(*Claims)
	return c
}

// bearer extracts a bearer token from a request.
func bearer(r *http.Request) string {
	if h := r.Header.Get("Authorization"); h != "" {
		if tok, ok := strings.CutPrefix(h, "Bearer "); ok {
			return strings.TrimSpace(tok)
		}
	}
	return strings.TrimSpace(r.Header.Get("X-API-Key"))
}
