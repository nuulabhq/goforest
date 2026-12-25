// Package auth provides pure-Go JWT authentication, PBKDF2 password hashing,
// API key verification, and NestJS-style RBAC guards for Forest.
// Use TenantGuard after authentication to scope Forest routes. For simple
// header or session checks see forest.HeaderGuard and forest.TenantSession.
package auth

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nuulabhq/goforest"
)

const principalCtxKey = "forest.auth.principal"

// Principal represents an authenticated identity stored in *forest.Ctx.
type Principal struct {
	Subject string         `json:"sub"`
	Roles   []string       `json:"roles,omitempty"`
	Scopes  []string       `json:"scopes,omitempty"`
	Issuer  string         `json:"iss,omitempty"`
	Meta    map[string]any `json:"meta,omitempty"`
}

// HasRole reports whether the principal has the given role.
func (p *Principal) HasRole(role string) bool {
	if p == nil {
		return false
	}
	for _, r := range p.Roles {
		if r == role {
			return true
		}
	}
	return false
}

// PrincipalFromCtx retrieves the authenticated Principal from Ctx.
func PrincipalFromCtx(ctx *forest.Ctx) (*Principal, bool) {
	if ctx == nil {
		return nil, false
	}
	return forest.GetAs[*Principal](ctx, principalCtxKey)
}

// SetPrincipal stores an authenticated Principal in Ctx.
func SetPrincipal(ctx *forest.Ctx, p *Principal) {
	ctx.Set(principalCtxKey, p)
}

// Claims represents standard + Forest JWT claims.
type Claims struct {
	Subject   string         `json:"sub"`
	Issuer    string         `json:"iss,omitempty"`
	Audience  string         `json:"aud,omitempty"`
	Roles     []string       `json:"roles,omitempty"`
	Scopes    []string       `json:"scopes,omitempty"`
	IssuedAt  int64          `json:"iat"`
	ExpiresAt int64          `json:"exp"`
	Meta      map[string]any `json:"meta,omitempty"`
}

// JWT signs and verifies HS256 JSON Web Tokens using pure Go stdlib crypto.
type JWT struct {
	secret []byte
	issuer string
	ttl    time.Duration
}

// JWTConfig configures the JWT service.
type JWTConfig struct {
	Secret string
	Issuer string
	TTL    time.Duration
}

// NewJWT creates a new HS256 JWT signer/verifier.
func NewJWT(cfg JWTConfig) (*JWT, error) {
	if len(cfg.Secret) < 16 {
		return nil, errors.New("auth: JWT secret must be at least 16 bytes")
	}
	ttl := cfg.TTL
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	return &JWT{
		secret: []byte(cfg.Secret),
		issuer: cfg.Issuer,
		ttl:    ttl,
	}, nil
}

var jwtHeaderB64 = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))

// Sign issues a signed JWT string for the given claims.
func (j *JWT) Sign(c Claims) (string, error) {
	now := time.Now().UTC()
	if c.IssuedAt == 0 {
		c.IssuedAt = now.Unix()
	}
	if c.ExpiresAt == 0 {
		c.ExpiresAt = now.Add(j.ttl).Unix()
	}
	if c.Issuer == "" {
		c.Issuer = j.issuer
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	payloadB64 := base64.RawURLEncoding.EncodeToString(payload)
	signingInput := jwtHeaderB64 + "." + payloadB64
	mac := hmac.New(sha256.New, j.secret)
	mac.Write([]byte(signingInput))
	sigB64 := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signingInput + "." + sigB64, nil
}

// Verify validates the JWT signature, expiry, and issuer, returning its Claims.
func (j *JWT) Verify(token string) (*Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("auth: malformed JWT")
	}
	hdrBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("auth: invalid JWT header")
	}
	var hdr struct {
		Alg string `json:"alg"`
	}
	if err := json.Unmarshal(hdrBytes, &hdr); err != nil || hdr.Alg != "HS256" {
		return nil, errors.New("auth: unsupported JWT algorithm")
	}

	signingInput := parts[0] + "." + parts[1]
	mac := hmac.New(sha256.New, j.secret)
	mac.Write([]byte(signingInput))
	expectedSig := mac.Sum(nil)
	gotSig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || subtle.ConstantTimeCompare(gotSig, expectedSig) != 1 {
		return nil, errors.New("auth: invalid JWT signature")
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("auth: invalid JWT payload")
	}
	var claims Claims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, errors.New("auth: invalid JWT claims")
	}
	if claims.ExpiresAt > 0 && time.Now().UTC().Unix() >= claims.ExpiresAt {
		return nil, errors.New("auth: JWT expired")
	}
	if j.issuer != "" && claims.Issuer != j.issuer {
		return nil, errors.New("auth: invalid JWT issuer")
	}
	return &claims, nil
}

// JWTGuard returns a Forest Guard that authenticates Bearer JWTs and sets Principal on Ctx.
func JWTGuard(jwt *JWT) forest.Guard {
	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		tok := ctx.BearerToken()
		if tok == "" {
			return false, forest.Unauthorized("missing bearer token")
		}
		claims, err := jwt.Verify(tok)
		if err != nil {
			return false, forest.Unauthorized("invalid or expired token")
		}
		SetPrincipal(ctx, &Principal{
			Subject: claims.Subject,
			Roles:   claims.Roles,
			Scopes:  claims.Scopes,
			Issuer:  claims.Issuer,
			Meta:    claims.Meta,
		})
		return true, nil
	})
}

// APIKeyGuard returns a Forest Guard that verifies X-API-Key or Bearer tokens in constant time.
func APIKeyGuard(validKeys ...string) forest.Guard {
	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		got := ctx.Header("X-API-Key")
		if got == "" {
			got = ctx.BearerToken()
		}
		if got == "" {
			return false, forest.Unauthorized("missing API key")
		}
		gotBytes := []byte(got)
		for _, k := range validKeys {
			if k != "" && subtle.ConstantTimeCompare(gotBytes, []byte(k)) == 1 {
				SetPrincipal(ctx, &Principal{Subject: "api-key", Roles: []string{"api"}})
				return true, nil
			}
		}
		return false, forest.Unauthorized("invalid API key")
	})
}

// RolesGuard requires the authenticated Principal to hold at least one of the listed roles.
func RolesGuard(roles ...string) forest.Guard {
	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		p, ok := PrincipalFromCtx(ctx)
		if !ok || p == nil {
			return false, forest.Unauthorized("authentication required")
		}
		for _, r := range roles {
			if p.HasRole(r) {
				return true, nil
			}
		}
		return false, forest.Forbidden("insufficient role")
	})
}

// HashPassword hashes a plaintext password using OWASP-recommended PBKDF2-HMAC-SHA256
// with a random 16-byte salt (100% pure Go stdlib).
func HashPassword(password string) (string, error) {
	const iterations = 210_000
	var salt [16]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return "", err
	}
	dk, err := pbkdf2.Key(sha256.New, password, salt[:], iterations, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s",
		iterations,
		base64.RawStdEncoding.EncodeToString(salt[:]),
		base64.RawStdEncoding.EncodeToString(dk),
	), nil
}

// VerifyPassword compares a plaintext password against a stored HashPassword digest.
func VerifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations < 10_000 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iterations, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

// Module registers *auth.JWT as a global provider in Forest's DI container.
func Module(cfg JWTConfig) *forest.Module {
	return forest.NewModule("auth").
		Global().
		Providers(forest.Factory(func(_ *forest.Container) (*JWT, error) {
			return NewJWT(cfg)
		}))
}
