package auth

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"

	"github.com/nuulabhq/goforest"
)

const (
	passportUserCtxKey     = "forest.auth.passport.user"
	passportStrategyCtxKey = "forest.auth.passport.strategy"
)

// PrincipalProvider may optionally be implemented by custom hydrated user structs
// returned by a Strategy so Passport automatically populates PrincipalFromCtx
// for RolesGuard, ScopesGuard, and PolicyGuard.
type PrincipalProvider interface {
	ToPrincipal() *Principal
}

// Strategy is Forest's pure-Go equivalent of a NestJS PassportStrategy.
// Authenticate validates request credentials and returns the hydrated user object
// (stored in ctx and retrievable via auth.User[T](ctx)).
type Strategy interface {
	Name() string
	Authenticate(ctx *forest.Ctx) (any, error)
}

type strategyFunc struct {
	name string
	fn   func(ctx *forest.Ctx) (any, error)
}

func (s strategyFunc) Name() string                              { return s.name }
func (s strategyFunc) Authenticate(ctx *forest.Ctx) (any, error) { return s.fn(ctx) }

// StrategyFunc adapts a named function into a Passport Strategy.
func StrategyFunc(name string, fn func(ctx *forest.Ctx) (any, error)) Strategy {
	return strategyFunc{name: name, fn: fn}
}

// SetUser stores the authenticated user object in ctx (and syncs Principal if applicable).
func SetUser(ctx *forest.Ctx, user any) {
	ctx.Set(passportUserCtxKey, user)
	switch u := user.(type) {
	case *Principal:
		if u != nil {
			SetPrincipal(ctx, u)
		}
	case Principal:
		cp := u
		SetPrincipal(ctx, &cp)
	case PrincipalProvider:
		if p := u.ToPrincipal(); p != nil {
			SetPrincipal(ctx, p)
		}
	}
}

// User retrieves the typed authenticated user hydrated by Passport from ctx
// (NestJS @Req() req.user equivalent).
func User[T any](ctx *forest.Ctx) (T, bool) {
	return forest.GetAs[T](ctx, passportUserCtxKey)
}

// AuthStrategyName returns the name of the Passport strategy that authenticated ctx.
func AuthStrategyName(ctx *forest.Ctx) string {
	name, _ := forest.GetAs[string](ctx, passportStrategyCtxKey)
	return name
}

/* ───────────────────────── Passport Registry & DI Module ───────────────────────── */

// Passport manages named authentication strategies and executes single- or
// multi-strategy guard chains (NestJS @nestjs/passport equivalent).
type Passport struct {
	mu         sync.RWMutex
	strategies map[string]Strategy
	defaultKey string
}

// NewPassport constructs a Passport registry pre-loaded with strategies.
func NewPassport(strategies ...Strategy) *Passport {
	p := &Passport{
		strategies: make(map[string]Strategy, len(strategies)),
	}
	for _, s := range strategies {
		p.Use(s)
	}
	return p
}

// Use registers (or replaces) a named Strategy on Passport.
func (p *Passport) Use(s Strategy) *Passport {
	if s == nil || strings.TrimSpace(s.Name()) == "" {
		return p
	}
	p.mu.Lock()
	p.strategies[s.Name()] = s
	if p.defaultKey == "" {
		p.defaultKey = s.Name()
	}
	p.mu.Unlock()
	return p
}

// Default sets the default strategy name used when AuthGuard() is called with no names.
func (p *Passport) Default(name string) *Passport {
	p.mu.Lock()
	p.defaultKey = name
	p.mu.Unlock()
	return p
}

// Get retrieves a registered Strategy by name.
func (p *Passport) Get(name string) (Strategy, bool) {
	p.mu.RLock()
	s, ok := p.strategies[name]
	p.mu.RUnlock()
	return s, ok
}

// Names returns all registered strategy names.
func (p *Passport) Names() []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]string, 0, len(p.strategies))
	for name := range p.strategies {
		out = append(out, name)
	}
	return out
}

// Authenticate tries the listed strategies in order (or the default strategy if empty),
// returning on the first strategy that succeeds and hydrating ctx.
func (p *Passport) Authenticate(ctx *forest.Ctx, names ...string) (any, string, error) {
	p.mu.RLock()
	targets := names
	if len(targets) == 0 && p.defaultKey != "" {
		targets = []string{p.defaultKey}
	}
	resolved := make([]Strategy, 0, len(targets))
	var missing []string
	for _, n := range targets {
		if s, ok := p.strategies[n]; ok {
			resolved = append(resolved, s)
		} else {
			missing = append(missing, n)
		}
	}
	p.mu.RUnlock()

	if len(resolved) == 0 {
		if len(missing) > 0 {
			return nil, "", forest.InternalServerError("passport strategy %q not registered", strings.Join(missing, ", "))
		}
		return nil, "", forest.InternalServerError("no passport strategy configured")
	}

	var lastErr error
	for _, strat := range resolved {
		user, err := strat.Authenticate(ctx)
		if err == nil && user != nil {
			SetUser(ctx, user)
			ctx.Set(passportStrategyCtxKey, strat.Name())
			return user, strat.Name(), nil
		}
		if err != nil {
			lastErr = err
		}
	}
	if lastErr != nil {
		var httpErr *forest.HTTPError
		if errors.As(lastErr, &httpErr) {
			return nil, "", httpErr
		}
		return nil, "", forest.Unauthorized("%v", lastErr)
	}
	return nil, "", forest.Unauthorized("authentication failed")
}

// Guard returns a forest.Guard bound directly to this Passport instance.
func (p *Passport) Guard(names ...string) forest.Guard {
	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		if _, _, err := p.Authenticate(ctx, names...); err != nil {
			return false, err
		}
		return true, nil
	})
}

// OptionalGuard returns a forest.Guard that hydrates User if any strategy succeeds,
// and still allows unauthenticated requests through if none succeed.
func (p *Passport) OptionalGuard(names ...string) forest.Guard {
	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		_, _, _ = p.Authenticate(ctx, names...)
		return true, nil
	})
}

// AuthGuard creates a DI-backed forest.Guard that resolves *Passport from ctx.Container()
// and executes the named strategy (or multi-strategy fallback chain) — NestJS AuthGuard('jwt') equivalent.
func AuthGuard(names ...string) forest.Guard {
	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		p, err := forest.Inject[*Passport](ctx)
		if err != nil || p == nil {
			return false, forest.InternalServerError("PassportModule not registered in app")
		}
		if _, _, err := p.Authenticate(ctx, names...); err != nil {
			return false, err
		}
		return true, nil
	})
}

// OptionalAuthGuard is the DI-backed optional variant of AuthGuard.
func OptionalAuthGuard(names ...string) forest.Guard {
	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		if p, err := forest.Inject[*Passport](ctx); err == nil && p != nil {
			_, _, _ = p.Authenticate(ctx, names...)
		}
		return true, nil
	})
}

// PassportModule creates a global Forest Module providing *Passport wired with strategies.
func PassportModule(strategies ...Strategy) *forest.Module {
	return forest.NewModule("passport").
		Global().
		Providers(forest.Value(NewPassport(strategies...)))
}

// PassportModuleFactory creates a global Forest Module whose strategies can resolve
// dependencies (e.g. ORM repositories or user services) from the DI container.
func PassportModuleFactory(build func(c *forest.Container) ([]Strategy, error)) *forest.Module {
	return forest.NewModule("passport").
		Global().
		Providers(forest.Factory(func(c *forest.Container) (*Passport, error) {
			strats, err := build(c)
			if err != nil {
				return nil, err
			}
			return NewPassport(strats...), nil
		}))
}

/* ───────────────────────── Built-In Strategies: Local, JWT, API Key, Session ───────────────────────── */

// LocalStrategyConfig customizes LocalStrategy credential extraction (passport-local equivalent).
type LocalStrategyConfig struct {
	Name          string // default "local"
	UsernameField string // default "username" (also falls back to "email")
	PasswordField string // default "password"
	Validate      func(ctx *forest.Ctx, username, password string) (any, error)
}

// NewLocalStrategy builds a username/email + password login strategy reading from
// JSON or form-encoded bodies without destroying the body for downstream handlers.
func NewLocalStrategy(cfg LocalStrategyConfig) Strategy {
	name := cfg.Name
	if name == "" {
		name = "local"
	}
	userField := cfg.UsernameField
	if userField == "" {
		userField = "username"
	}
	passField := cfg.PasswordField
	if passField == "" {
		passField = "password"
	}
	return StrategyFunc(name, func(ctx *forest.Ctx) (any, error) {
		if cfg.Validate == nil {
			return nil, forest.InternalServerError("local strategy Validate function is nil")
		}
		var username, password string
		ct := strings.ToLower(ctx.Header("Content-Type"))
		if strings.Contains(ct, "application/x-www-form-urlencoded") {
			if err := ctx.Request().ParseForm(); err != nil {
				return nil, forest.Unauthorized("invalid login form")
			}
			username = strings.TrimSpace(ctx.Request().FormValue(userField))
			if username == "" && userField == "username" {
				username = strings.TrimSpace(ctx.Request().FormValue("email"))
			}
			password = ctx.Request().FormValue(passField)
		} else {
			raw := ctx.RawBody()
			if raw == nil && ctx.Request().Body != nil {
				b, err := io.ReadAll(io.LimitReader(ctx.Request().Body, 1<<20))
				_ = ctx.Request().Body.Close()
				if err != nil {
					return nil, forest.Unauthorized("failed to read credentials")
				}
				raw = b
				ctx.Request().Body = io.NopCloser(bytes.NewReader(raw))
			}
			var payload map[string]any
			if err := json.Unmarshal(raw, &payload); err != nil {
				return nil, forest.Unauthorized("invalid login payload")
			}
			if v, ok := payload[userField].(string); ok {
				username = strings.TrimSpace(v)
			}
			if username == "" && userField == "username" {
				if v, ok := payload["email"].(string); ok {
					username = strings.TrimSpace(v)
				}
			}
			if v, ok := payload[passField].(string); ok {
				password = v
			}
		}
		if username == "" || password == "" {
			return nil, forest.Unauthorized("missing credentials")
		}
		user, err := cfg.Validate(ctx, username, password)
		if err != nil {
			var httpErr *forest.HTTPError
			if errors.As(err, &httpErr) {
				return nil, httpErr
			}
			return nil, forest.Unauthorized("%v", err)
		}
		if user == nil {
			return nil, forest.Unauthorized("invalid credentials")
		}
		return user, nil
	})
}

// TokenExtractor extracts a raw token string from an incoming request (passport-jwt ExtractJwt style).
type TokenExtractor func(ctx *forest.Ctx) string

// FromBearer extracts a token from "Authorization: Bearer <token>".
func FromBearer() TokenExtractor {
	return func(ctx *forest.Ctx) string { return ctx.BearerToken() }
}

// FromCookie extracts a token from a named HTTP cookie.
func FromCookie(name string) TokenExtractor {
	return func(ctx *forest.Ctx) string {
		if ck, err := ctx.Cookie(name); err == nil {
			return strings.TrimSpace(ck.Value)
		}
		return ""
	}
}

// FromQuery extracts a token from a URL query parameter (useful for WebSockets/SSE).
func FromQuery(param string) TokenExtractor {
	return func(ctx *forest.Ctx) string { return strings.TrimSpace(ctx.Query(param)) }
}

// FromHeader extracts a token from an arbitrary HTTP header.
func FromHeader(header string) TokenExtractor {
	return func(ctx *forest.Ctx) string { return strings.TrimSpace(ctx.Header(header)) }
}

// ChainExtractors tries extractors in order and returns the first non-empty token.
func ChainExtractors(extractors ...TokenExtractor) TokenExtractor {
	return func(ctx *forest.Ctx) string {
		for _, ex := range extractors {
			if ex != nil {
				if tok := ex(ctx); tok != "" {
					return tok
				}
			}
		}
		return ""
	}
}

// JWTStrategyConfig configures NewJWTStrategy (passport-jwt equivalent).
type JWTStrategyConfig struct {
	Name      string         // default "jwt"
	Verifier  TokenVerifier  // *JWT (HS256) or *EdDSAJWT (Ed25519)
	Extractor TokenExtractor // default FromBearer()
	// Validate optionally hydrates a domain user or checks revocation from verified JWT claims.
	// If nil, returns *Principal mapped from claims.
	Validate func(ctx *forest.Ctx, claims *Claims) (any, error)
}

// NewJWTStrategy builds a pluggable JWT strategy supporting custom extractors and user hydration.
func NewJWTStrategy(cfg JWTStrategyConfig) Strategy {
	name := cfg.Name
	if name == "" {
		name = "jwt"
	}
	extractor := cfg.Extractor
	if extractor == nil {
		extractor = FromBearer()
	}
	return StrategyFunc(name, func(ctx *forest.Ctx) (any, error) {
		if cfg.Verifier == nil {
			return nil, forest.InternalServerError("jwt strategy Verifier is nil")
		}
		tok := extractor(ctx)
		if tok == "" {
			return nil, forest.Unauthorized("missing jwt token")
		}
		claims, err := cfg.Verifier.Verify(tok)
		if err != nil {
			return nil, forest.Unauthorized("invalid or expired jwt token")
		}
		if cfg.Validate != nil {
			user, err := cfg.Validate(ctx, claims)
			if err != nil {
				var httpErr *forest.HTTPError
				if errors.As(err, &httpErr) {
					return nil, httpErr
				}
				return nil, forest.Unauthorized("%v", err)
			}
			if user == nil {
				return nil, forest.Unauthorized("token user rejected")
			}
			return user, nil
		}
		return claimsToPrincipal(claims), nil
	})
}

// APIKeyStrategyConfig configures NewAPIKeyStrategy.
type APIKeyStrategyConfig struct {
	Name       string // default "api-key"
	HeaderName string // default "X-API-Key"
	QueryParam string // optional fallback query parameter
	Validate   func(ctx *forest.Ctx, key string) (any, error)
}

// NewAPIKeyStrategy builds a pluggable API-key strategy for Passport guard chains.
func NewAPIKeyStrategy(cfg APIKeyStrategyConfig) Strategy {
	name := cfg.Name
	if name == "" {
		name = "api-key"
	}
	hdr := cfg.HeaderName
	if hdr == "" {
		hdr = "X-API-Key"
	}
	return StrategyFunc(name, func(ctx *forest.Ctx) (any, error) {
		if cfg.Validate == nil {
			return nil, forest.InternalServerError("api-key strategy Validate is nil")
		}
		key := strings.TrimSpace(ctx.Header(hdr))
		if key == "" && cfg.QueryParam != "" {
			key = strings.TrimSpace(ctx.Query(cfg.QueryParam))
		}
		if key == "" {
			return nil, forest.Unauthorized("missing API key")
		}
		user, err := cfg.Validate(ctx, key)
		if err != nil {
			var httpErr *forest.HTTPError
			if errors.As(err, &httpErr) {
				return nil, httpErr
			}
			return nil, forest.Unauthorized("%v", err)
		}
		if user == nil {
			return nil, forest.Unauthorized("invalid API key")
		}
		return user, nil
	})
}

// NewSessionStrategy builds a Passport Strategy backed by Forest's encrypted SessionManager.
// deserialize optionally hydrates a domain user from the decrypted *Principal (returns *Principal if nil).
func NewSessionStrategy(sessions *SessionManager, deserialize func(ctx *forest.Ctx, p *Principal) (any, error), name ...string) Strategy {
	stratName := "session"
	if len(name) > 0 && name[0] != "" {
		stratName = name[0]
	}
	return StrategyFunc(stratName, func(ctx *forest.Ctx) (any, error) {
		if sessions == nil {
			return nil, forest.InternalServerError("session strategy SessionManager is nil")
		}
		p, err := sessions.Get(ctx)
		if err != nil || p == nil {
			return nil, forest.Unauthorized("missing or invalid session")
		}
		if deserialize != nil {
			user, err := deserialize(ctx, p)
			if err != nil {
				return nil, forest.Unauthorized("%v", err)
			}
			if user == nil {
				return nil, forest.Unauthorized("invalid session user")
			}
			return user, nil
		}
		return p, nil
	})
}
