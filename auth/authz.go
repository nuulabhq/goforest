package auth

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/redis/go-redis/v9"

	"github.com/nuulabhq/goforest"
)

/* ───────────────────────── Additional Authentication Guards ───────────────────────── */

// TokenVerifier is satisfied by both *JWT (HS256) and *EdDSAJWT (Ed25519).
type TokenVerifier interface {
	Verify(token string) (*Claims, error)
}

// VerifierGuard authenticates Bearer JWTs using any TokenVerifier (HS256 or EdDSA).
func VerifierGuard(v TokenVerifier) forest.Guard {
	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		tok := ctx.BearerToken()
		if tok == "" {
			return false, forest.Unauthorized("missing bearer token")
		}
		claims, err := v.Verify(tok)
		if err != nil {
			return false, forest.Unauthorized("invalid or expired token")
		}
		SetPrincipal(ctx, claimsToPrincipal(claims))
		return true, nil
	})
}

// OptionalJWTGuard attaches a Principal if a valid Bearer token is present,
// but lets unauthenticated requests proceed (for public-with-optional-auth routes).
func OptionalJWTGuard(v TokenVerifier) forest.Guard {
	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		if tok := ctx.BearerToken(); tok != "" {
			if claims, err := v.Verify(tok); err == nil {
				SetPrincipal(ctx, claimsToPrincipal(claims))
			}
		}
		return true, nil
	})
}

// BasicAuthGuard enforces HTTP Basic authentication via a custom verifier function.
func BasicAuthGuard(verify func(ctx *forest.Ctx, username, password string) (*Principal, bool)) forest.Guard {
	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		hdr := ctx.Header("Authorization")
		if len(hdr) <= 6 || !strings.EqualFold(hdr[:6], "Basic ") {
			ctx.SetHeader("WWW-Authenticate", `Basic realm="forest"`)
			return false, forest.Unauthorized("missing basic credentials")
		}
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(hdr[6:]))
		if err != nil {
			return false, forest.Unauthorized("malformed basic credentials")
		}
		user, pass, ok := strings.Cut(string(decoded), ":")
		if !ok {
			return false, forest.Unauthorized("malformed basic credentials")
		}
		p, valid := verify(ctx, user, pass)
		if !valid {
			ctx.SetHeader("WWW-Authenticate", `Basic realm="forest"`)
			return false, forest.Unauthorized("invalid credentials")
		}
		if p == nil {
			p = &Principal{Subject: user}
		}
		SetPrincipal(ctx, p)
		return true, nil
	})
}

// OIDCGuard creates a Forest Guard backed by an OpenID Connect provider's JWKS
// (Auth0, Clerk, Okta, Cognito, Google, Keycloak) via coreos/go-oidc.
func OIDCGuard(ctx context.Context, issuerURL, clientID string) (forest.Guard, error) {
	provider, err := oidc.NewProvider(ctx, issuerURL)
	if err != nil {
		return nil, err
	}
	verifier := provider.Verifier(&oidc.Config{ClientID: clientID})
	return forest.GuardFunc(func(c *forest.Ctx) (bool, error) {
		tok := c.BearerToken()
		if tok == "" {
			return false, forest.Unauthorized("missing bearer token")
		}
		idTok, err := verifier.Verify(c.Context(), tok)
		if err != nil {
			return false, forest.Unauthorized("invalid OIDC token")
		}
		var rawClaims map[string]any
		_ = idTok.Claims(&rawClaims)
		SetPrincipal(c, &Principal{
			Subject: idTok.Subject,
			Issuer:  idTok.Issuer,
			Meta:    rawClaims,
		})
		return true, nil
	}), nil
}

/* ───────────────────────── Encrypted HttpOnly Cookie Sessions ───────────────────────── */

// SessionConfig configures stateless AES-256-GCM encrypted HttpOnly cookie sessions.
type SessionConfig struct {
	CookieName string
	Secret     string
	TTL        time.Duration
	Secure     bool
	SameSite   http.SameSite
	Path       string
}

type sessionPayload struct {
	Principal Principal `json:"p"`
	ExpiresAt int64     `json:"exp"`
}

// SessionManager issues and verifies tamper-proof, AES-256-GCM encrypted cookie sessions.
type SessionManager struct {
	cfg    SessionConfig
	cipher *Cipher
}

// NewSessionManager creates an encrypted cookie SessionManager.
func NewSessionManager(cfg SessionConfig) (*SessionManager, error) {
	c, err := NewCipherFromSecret(cfg.Secret)
	if err != nil {
		return nil, err
	}
	if cfg.CookieName == "" {
		cfg.CookieName = "forest_session"
	}
	if cfg.TTL <= 0 {
		cfg.TTL = 24 * time.Hour
	}
	if cfg.SameSite == 0 {
		cfg.SameSite = http.SameSiteLaxMode
	}
	if cfg.Path == "" {
		cfg.Path = "/"
	}
	return &SessionManager{cfg: cfg, cipher: c}, nil
}

// Set encrypts principal into an HttpOnly SameSite cookie on ctx.
func (s *SessionManager) Set(ctx *forest.Ctx, p Principal) error {
	raw, err := json.Marshal(sessionPayload{
		Principal: p,
		ExpiresAt: time.Now().UTC().Add(s.cfg.TTL).Unix(),
	})
	if err != nil {
		return err
	}
	sealed, err := s.cipher.EncryptString(string(raw), []byte(s.cfg.CookieName))
	if err != nil {
		return err
	}
	ctx.SetCookie(&http.Cookie{
		Name:     s.cfg.CookieName,
		Value:    sealed,
		Path:     s.cfg.Path,
		MaxAge:   int(s.cfg.TTL.Seconds()),
		HttpOnly: true,
		Secure:   s.cfg.Secure,
		SameSite: s.cfg.SameSite,
	})
	return nil
}

// Get decrypts and validates the session cookie on ctx.
func (s *SessionManager) Get(ctx *forest.Ctx) (*Principal, error) {
	ck, err := ctx.Cookie(s.cfg.CookieName)
	if err != nil || ck.Value == "" {
		return nil, errors.New("auth: missing session cookie")
	}
	plain, err := s.cipher.DecryptString(ck.Value, []byte(s.cfg.CookieName))
	if err != nil {
		return nil, errors.New("auth: invalid session cookie")
	}
	var sp sessionPayload
	if err := json.Unmarshal([]byte(plain), &sp); err != nil {
		return nil, errors.New("auth: corrupt session cookie")
	}
	if sp.ExpiresAt > 0 && time.Now().UTC().Unix() >= sp.ExpiresAt {
		return nil, errors.New("auth: session expired")
	}
	return &sp.Principal, nil
}

// Clear expires the session cookie on ctx.
func (s *SessionManager) Clear(ctx *forest.Ctx) {
	ctx.SetCookie(&http.Cookie{
		Name:     s.cfg.CookieName,
		Value:    "",
		Path:     s.cfg.Path,
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.cfg.Secure,
		SameSite: s.cfg.SameSite,
	})
}

// Guard returns a Forest Guard requiring a valid encrypted session cookie.
func (s *SessionManager) Guard() forest.Guard {
	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		p, err := s.Get(ctx)
		if err != nil {
			return false, forest.Unauthorized("valid session required")
		}
		SetPrincipal(ctx, p)
		return true, nil
	})
}

/* ───────────────────────── Scopes & CASL-Style Policy / ABAC Authorization ───────────────────────── */

// HasScope reports whether the Principal holds the requested OAuth/API scope.
func (p *Principal) HasScope(scope string) bool {
	if p == nil {
		return false
	}
	for _, s := range p.Scopes {
		if s == scope || s == "*" {
			return true
		}
	}
	return false
}

// ScopesGuard requires the authenticated Principal to hold ALL listed scopes.
func ScopesGuard(required ...string) forest.Guard {
	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		p, ok := PrincipalFromCtx(ctx)
		if !ok || p == nil {
			return false, forest.Unauthorized("authentication required")
		}
		for _, sc := range required {
			if !p.HasScope(sc) {
				return false, forest.Forbidden("missing required scope %q", sc)
			}
		}
		return true, nil
	})
}

// AnyScopeGuard requires the authenticated Principal to hold AT LEAST ONE listed scope.
func AnyScopeGuard(scopes ...string) forest.Guard {
	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		p, ok := PrincipalFromCtx(ctx)
		if !ok || p == nil {
			return false, forest.Unauthorized("authentication required")
		}
		for _, sc := range scopes {
			if p.HasScope(sc) {
				return true, nil
			}
		}
		return false, forest.Forbidden("insufficient scope")
	})
}

// PolicyFunc evaluates an arbitrary ABAC / resource-ownership authorization policy.
type PolicyFunc func(ctx *forest.Ctx, p *Principal) (bool, error)

// PolicyGuard runs one or more PolicyFuncs against the authenticated Principal
// (NestJS PoliciesGuard / CASL equivalent).
func PolicyGuard(policies ...PolicyFunc) forest.Guard {
	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		p, ok := PrincipalFromCtx(ctx)
		if !ok || p == nil {
			return false, forest.Unauthorized("authentication required")
		}
		for _, pol := range policies {
			allowed, err := pol(ctx, p)
			if err != nil {
				return false, err
			}
			if !allowed {
				return false, forest.Forbidden("policy denied access")
			}
		}
		return true, nil
	})
}

// AbilityRule defines a single CASL-style permission rule (role/subject -> action on resource + optional condition).
type AbilityRule struct {
	Role      string // "*" matches any authenticated principal
	Action    string // e.g. "read", "create", "update", "delete", "manage" ("*"/"manage" = all)
	Resource  string // e.g. "article", "user", "*"
	Condition func(p *Principal, target any) bool
	Deny      bool
}

// Ability is a lightweight CASL-style RBAC + ABAC authorization engine.
type Ability struct {
	mu    sync.RWMutex
	rules []AbilityRule
}

// NewAbility creates a new Ability rule engine.
func NewAbility() *Ability { return &Ability{} }

// Allow grants role permission to perform action on resource (with optional ABAC condition).
func (a *Ability) Allow(role, action, resource string, cond ...func(p *Principal, target any) bool) *Ability {
	rule := AbilityRule{Role: role, Action: action, Resource: resource}
	if len(cond) > 0 {
		rule.Condition = cond[0]
	}
	a.mu.Lock()
	a.rules = append(a.rules, rule)
	a.mu.Unlock()
	return a
}

// Deny explicitly denies role from performing action on resource (deny takes precedence).
func (a *Ability) Deny(role, action, resource string, cond ...func(p *Principal, target any) bool) *Ability {
	rule := AbilityRule{Role: role, Action: action, Resource: resource, Deny: true}
	if len(cond) > 0 {
		rule.Condition = cond[0]
	}
	a.mu.Lock()
	a.rules = append(a.rules, rule)
	a.mu.Unlock()
	return a
}

// Can evaluates whether principal p may perform action on resource (optionally against a target entity).
func (a *Ability) Can(p *Principal, action, resource string, target ...any) bool {
	if p == nil {
		return false
	}
	var tgt any
	if len(target) > 0 {
		tgt = target[0]
	}
	a.mu.RLock()
	rules := append([]AbilityRule(nil), a.rules...)
	a.mu.RUnlock()

	allowed := false
	for _, r := range rules {
		if !ruleMatchesPrincipal(r.Role, p) {
			continue
		}
		if r.Action != "*" && r.Action != "manage" && r.Action != action {
			continue
		}
		if r.Resource != "*" && r.Resource != resource {
			continue
		}
		if r.Condition != nil && !r.Condition(p, tgt) {
			continue
		}
		if r.Deny {
			return false
		}
		allowed = true
	}
	return allowed
}

// Guard returns a Forest Guard checking Ability.Can(principal, action, resource).
func (a *Ability) Guard(action, resource string) forest.Guard {
	return PolicyGuard(func(_ *forest.Ctx, p *Principal) (bool, error) {
		return a.Can(p, action, resource), nil
	})
}

func ruleMatchesPrincipal(role string, p *Principal) bool {
	if role == "*" {
		return true
	}
	return p.HasRole(role)
}

func claimsToPrincipal(claims *Claims) *Principal {
	return &Principal{
		Subject: claims.Subject,
		Roles:   claims.Roles,
		Scopes:  claims.Scopes,
		Issuer:  claims.Issuer,
		Meta:    claims.Meta,
	}
}

/* ───────────────────────── Distributed Redis RateLimitStore ───────────────────────── */

// RedisRateLimitStore implements forest.RateLimitStore using Redis INCR + EXPIRE
// for multi-instance distributed rate limiting (NestJS ThrottlerStorageRedis equivalent).
type RedisRateLimitStore struct {
	rdb    *redis.Client
	prefix string
}

// NewRedisRateLimitStore creates a distributed Redis RateLimitStore.
func NewRedisRateLimitStore(rdb *redis.Client, prefix ...string) *RedisRateLimitStore {
	pfx := "forest:rl:"
	if len(prefix) > 0 && prefix[0] != "" {
		pfx = prefix[0]
	}
	return &RedisRateLimitStore{rdb: rdb, prefix: pfx}
}

// Allow increments the distributed window counter in Redis and returns (allowed, remaining, resetAt).
func (r *RedisRateLimitStore) Allow(ctx context.Context, key string, limit int, window time.Duration) (bool, int, time.Time) {
	fullKey := r.prefix + key
	count, err := r.rdb.Incr(ctx, fullKey).Result()
	if err != nil {
		// Fail open on transient Redis error so rate-limiter outage doesn't take down API
		return true, limit, time.Now().Add(window)
	}
	if count == 1 {
		_ = r.rdb.Expire(ctx, fullKey, window).Err()
	}
	ttl, err := r.rdb.TTL(ctx, fullKey).Result()
	if err != nil || ttl < 0 {
		ttl = window
	}
	rem := limit - int(count)
	if rem < 0 {
		rem = 0
	}
	return int(count) <= limit, rem, time.Now().Add(ttl)
}

// ConstantTimeEqual compares two strings in constant time.
func ConstantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
