package forest

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

/* ───────────────────────── Full Helmet Security Headers ───────────────────────── */

// HelmetConfig configures comprehensive HTTP security headers (NestJS Helmet equivalent).
type HelmetConfig struct {
	ContentSecurityPolicy     string // e.g. "default-src 'self'"
	CrossOriginOpenerPolicy   string // default "same-origin"
	CrossOriginResourcePolicy string // default "same-origin"
	CrossOriginEmbedderPolicy string // optional, e.g. "require-corp"
	ReferrerPolicy            string // default "strict-origin-when-cross-origin"
	FrameOptions              string // default "DENY"
	HSTSMaxAge                time.Duration // default 365 days
	HSTSIncludeSubDomains     bool
	HSTSPreload               bool
	PermissionsPolicy         string // e.g. "geolocation=(), microphone=(), camera=()"
	DNSPrefetchControl        string // default "off"
	NoSniff                   bool   // default true
}

// DefaultHelmetConfig returns production-hardened Helmet defaults.
func DefaultHelmetConfig() HelmetConfig {
	return HelmetConfig{
		ContentSecurityPolicy:     "default-src 'self'; base-uri 'self'; frame-ancestors 'none'; object-src 'none'",
		CrossOriginOpenerPolicy:   "same-origin",
		CrossOriginResourcePolicy: "same-origin",
		ReferrerPolicy:            "strict-origin-when-cross-origin",
		FrameOptions:              "DENY",
		HSTSMaxAge:                365 * 24 * time.Hour,
		HSTSIncludeSubDomains:     true,
		PermissionsPolicy:         "geolocation=(), microphone=(), camera=()",
		DNSPrefetchControl:        "off",
		NoSniff:                   true,
	}
}

// Helmet sets comprehensive HTTP security response headers (NestJS Helmet equivalent).
func Helmet(cfg ...HelmetConfig) Middleware {
	c := DefaultHelmetConfig()
	if len(cfg) > 0 {
		c = cfg[0]
	}

	var hstsVal string
	if c.HSTSMaxAge > 0 {
		hstsVal = "max-age=" + strconv.Itoa(int(c.HSTSMaxAge.Seconds()))
		if c.HSTSIncludeSubDomains {
			hstsVal += "; includeSubDomains"
		}
		if c.HSTSPreload {
			hstsVal += "; preload"
		}
	}

	return func(next HandlerFunc) HandlerFunc {
		return func(ctx *Ctx) error {
			if c.NoSniff {
				ctx.SetHeader("X-Content-Type-Options", "nosniff")
			}
			if c.FrameOptions != "" {
				ctx.SetHeader("X-Frame-Options", c.FrameOptions)
			}
			if c.ReferrerPolicy != "" {
				ctx.SetHeader("Referrer-Policy", c.ReferrerPolicy)
			}
			if c.ContentSecurityPolicy != "" {
				ctx.SetHeader("Content-Security-Policy", c.ContentSecurityPolicy)
			}
			if c.CrossOriginOpenerPolicy != "" {
				ctx.SetHeader("Cross-Origin-Opener-Policy", c.CrossOriginOpenerPolicy)
			}
			if c.CrossOriginResourcePolicy != "" {
				ctx.SetHeader("Cross-Origin-Resource-Policy", c.CrossOriginResourcePolicy)
			}
			if c.CrossOriginEmbedderPolicy != "" {
				ctx.SetHeader("Cross-Origin-Embedder-Policy", c.CrossOriginEmbedderPolicy)
			}
			if c.PermissionsPolicy != "" {
				ctx.SetHeader("Permissions-Policy", c.PermissionsPolicy)
			}
			if c.DNSPrefetchControl != "" {
				ctx.SetHeader("X-DNS-Prefetch-Control", c.DNSPrefetchControl)
			}
			if hstsVal != "" {
				ctx.SetHeader("Strict-Transport-Security", hstsVal)
			}
			ctx.SetHeader("X-XSS-Protection", "0")
			return next(ctx)
		}
	}
}

/* ───────────────────────── CSRF Protection (HMAC Double-Submit Cookie) ───────────────────────── */

// CSRFConfig configures Cross-Site Request Forgery protection (NestJS CSRF equivalent).
type CSRFConfig struct {
	// Secret signs the CSRF token cookie (auto-generated per process if empty).
	Secret string
	// CookieName is the CSRF cookie name (default "forest_csrf").
	CookieName string
	// HeaderName is the request header carrying the CSRF token (default "X-CSRF-Token").
	HeaderName string
	// SameSite controls cookie SameSite attribute (default http.SameSiteLaxMode).
	SameSite http.SameSite
	// Secure marks the CSRF cookie as HTTPS-only.
	Secure bool
	// Path sets the cookie path (default "/").
	Path string
	// ExemptPaths lists path prefixes exempt from CSRF verification (e.g. "/webhooks/").
	ExemptPaths []string
}

const csrfTokenCtxKey = "forest.csrf.token"

// CSRFToken retrieves the active CSRF token for the current request (e.g. to render in forms/JSON).
func CSRFToken(ctx *Ctx) string {
	tok, _ := GetAs[string](ctx, csrfTokenCtxKey)
	return tok
}

// CSRF enforces HMAC-signed Double-Submit Cookie CSRF protection on state-changing
// HTTP methods (POST, PUT, PATCH, DELETE). Safe methods (GET, HEAD, OPTIONS)
// automatically issue/refresh the signed CSRF cookie and expose it via CSRFToken(ctx).
func CSRF(cfg ...CSRFConfig) Middleware {
	var c CSRFConfig
	if len(cfg) > 0 {
		c = cfg[0]
	}
	if c.CookieName == "" {
		c.CookieName = "forest_csrf"
	}
	if c.HeaderName == "" {
		c.HeaderName = "X-CSRF-Token"
	}
	if c.SameSite == 0 {
		c.SameSite = http.SameSiteLaxMode
	}
	if c.Path == "" {
		c.Path = "/"
	}
	secret := []byte(c.Secret)
	if len(secret) == 0 {
		secret = make([]byte, 32)
		_, _ = rand.Read(secret)
	}

	sign := func(nonce string) string {
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte(nonce))
		return nonce + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	}
	verify := func(tok string) bool {
		nonce, sig, ok := strings.Cut(tok, ".")
		if !ok || nonce == "" || sig == "" {
			return false
		}
		want := sign(nonce)
		return subtle.ConstantTimeCompare([]byte(want), []byte(tok)) == 1
	}
	newToken := func() string {
		var b [24]byte
		_, _ = rand.Read(b[:])
		return sign(base64.RawURLEncoding.EncodeToString(b[:]))
	}

	return func(next HandlerFunc) HandlerFunc {
		return func(ctx *Ctx) error {
			for _, pfx := range c.ExemptPaths {
				if strings.HasPrefix(ctx.Path(), pfx) {
					return next(ctx)
				}
			}

			var cookieTok string
			if ck, err := ctx.Cookie(c.CookieName); err == nil && verify(ck.Value) {
				cookieTok = ck.Value
			}

			method := ctx.Method()
			if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
				if cookieTok == "" {
					cookieTok = newToken()
					ctx.SetCookie(&http.Cookie{
						Name:     c.CookieName,
						Value:    cookieTok,
						Path:     c.Path,
						HttpOnly: false, // JS clients read cookie to echo in X-CSRF-Token header
						Secure:   c.Secure,
						SameSite: c.SameSite,
					})
				}
				ctx.Set(csrfTokenCtxKey, cookieTok)
				return next(ctx)
			}

			// Mutating request: require matching valid HMAC-signed token in cookie AND header
			if cookieTok == "" {
				return Forbidden("invalid or missing CSRF cookie")
			}
			hdrTok := ctx.Header(c.HeaderName)
			if hdrTok == "" || subtle.ConstantTimeCompare([]byte(cookieTok), []byte(hdrTok)) != 1 {
				return Forbidden("invalid or missing CSRF token")
			}
			ctx.Set(csrfTokenCtxKey, cookieTok)
			return next(ctx)
		}
	}
}

/* ───────────────────────── Multi-Tier & Distributed Rate Limiting (@nestjs/throttler) ───────────────────────── */

// RateLimitStore abstracts rate-limit counter persistence (in-memory or Redis).
type RateLimitStore interface {
	Allow(ctx context.Context, key string, limit int, window time.Duration) (allowed bool, remaining int, resetAt time.Time)
}

// MemoryRateLimitStore is a concurrency-safe in-memory token-bucket RateLimitStore.
type MemoryRateLimitStore struct {
	mu      sync.Mutex
	buckets map[string]*rateBucket
}

// NewMemoryRateLimitStore creates an in-memory RateLimitStore.
func NewMemoryRateLimitStore() *MemoryRateLimitStore {
	return &MemoryRateLimitStore{buckets: make(map[string]*rateBucket)}
}

func (m *MemoryRateLimitStore) Allow(_ context.Context, key string, limit int, window time.Duration) (bool, int, time.Time) {
	if limit <= 0 {
		limit = 100
	}
	if window <= 0 {
		window = time.Minute
	}
	refillRate := float64(limit) / window.Seconds()
	now := time.Now()

	m.mu.Lock()
	b, ok := m.buckets[key]
	if !ok {
		b = &rateBucket{tokens: float64(limit), lastRefill: now}
		m.buckets[key] = b
	} else {
		elapsed := now.Sub(b.lastRefill).Seconds()
		b.tokens += elapsed * refillRate
		if b.tokens > float64(limit) {
			b.tokens = float64(limit)
		}
		b.lastRefill = now
	}
	allowed := b.tokens >= 1.0
	if allowed {
		b.tokens -= 1.0
	}
	rem := int(b.tokens)
	m.mu.Unlock()
	return allowed, rem, now.Add(window)
}

// ThrottleTier defines a named rate-limit rule (e.g. short burst + long sustained window,
// matching @nestjs/throttler's multi-tier configuration).
type ThrottleTier struct {
	Name    string
	Limit   int
	Window  time.Duration
	KeyFunc func(ctx *Ctx) string
	Store   RateLimitStore
}

// Throttle enforces one or more rate-limit tiers as HTTP Middleware.
func Throttle(tiers ...ThrottleTier) Middleware {
	guard := ThrottleGuard(tiers...)
	return func(next HandlerFunc) HandlerFunc {
		return func(ctx *Ctx) error {
			ok, err := guard.CanActivate(ctx)
			if err != nil {
				return err
			}
			if !ok {
				return TooManyRequests("rate limit exceeded")
			}
			return next(ctx)
		}
	}
}

// ThrottleGuard enforces one or more rate-limit tiers as a Guard usable on both
// HTTP routes AND GraphQL Queries/Mutations/FieldResolvers!
func ThrottleGuard(tiers ...ThrottleTier) Guard {
	normalized := make([]ThrottleTier, len(tiers))
	for i, t := range tiers {
		if t.Name == "" {
			t.Name = "tier" + strconv.Itoa(i)
		}
		if t.Limit <= 0 {
			t.Limit = 100
		}
		if t.Window <= 0 {
			t.Window = time.Minute
		}
		if t.KeyFunc == nil {
			t.KeyFunc = func(ctx *Ctx) string { return ctx.ClientIP() }
		}
		if t.Store == nil {
			t.Store = NewMemoryRateLimitStore()
		}
		normalized[i] = t
	}

	return GuardFunc(func(ctx *Ctx) (bool, error) {
		for _, t := range normalized {
			key := t.Name + ":" + t.KeyFunc(ctx)
			allowed, rem, resetAt := t.Store.Allow(ctx.Context(), key, t.Limit, t.Window)
			ctx.SetHeader("X-RateLimit-Limit", strconv.Itoa(t.Limit))
			ctx.SetHeader("X-RateLimit-Remaining", strconv.Itoa(rem))
			ctx.SetHeader("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			if !allowed {
				retryAfter := int(time.Until(resetAt).Seconds())
				if retryAfter < 1 {
					retryAfter = 1
				}
				ctx.SetHeader("Retry-After", strconv.Itoa(retryAfter))
				return false, TooManyRequests("rate limit exceeded (%s)", t.Name)
			}
		}
		return true, nil
	})
}
