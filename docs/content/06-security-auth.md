# Security, Auth & Passport

Choose how callers establish an identity, which actions that identity can perform and where the application checks ownership of an individual record.

Building a browser or mobile sign-in screen? [Try the local SDK login](/docs/sdks/sdk-services), then [implement user registration, password recovery, device revocation, MFA, SSO and passkeys](/docs/sdks/identity-providers). The generated REST and GraphQL APIs use the same account and tenant policies.

For a service that already receives its own bearer tokens, start with [auth.JWTGuard](/docs/security-auth/jwt-guard). This route reads the principal established by the guard. The next guard restricts access to callers with the required scope.

```go
package example

import (
	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
)

func MountAccount(r *forest.Router, tokens *auth.JWT) {
	r.GET("/account", func(c *forest.Ctx) error {
		p, ok := auth.PrincipalFromCtx(c)
		if !ok {
			return forest.Unauthorized("sign in required")
		}
		return c.OK(map[string]string{"id": p.Subject})
	}).Guards(auth.JWTGuard(tokens), auth.ScopesGuard("account:read"))
}
```

Register `MountAccount(app.Router(), tokens)` before application startup. A missing or rejected bearer token gives `401`. A valid caller without `account:read` gets `403`. A successful request returns the caller’s own ID. Choose Passport when the service needs several named strategies or a richer application-specific user. Resource rules belong in [authorization](/docs/security-auth/authorization), after the identity is available.

## Pure-Go Passport (`PassportModule` & `AuthGuard`)

[Authenticate a request with Passport](/docs/security-auth/passport).

Register one or more named strategies with `auth.PassportModule` (or `auth.PassportModuleFactory` when strategies need DI dependencies like an ORM repository):

```go
type AuthUser struct {
	ID    string
	Email string
	Roles []string
	Scopes []string
}

// Implement auth.PrincipalProvider so RolesGuard, ScopesGuard & PolicyGuard work seamlessly.
func (u AuthUser) ToPrincipal() *auth.Principal {
	return &auth.Principal{Subject: u.ID, Roles: u.Roles, Scopes: u.Scopes}
}

jwtSvc, err := auth.NewJWT(auth.JWTConfig{
	Secret: os.Getenv("JWT_SECRET"),
	Issuer: "timber-api",
	TTL:    15 * time.Minute,
})

if err != nil { return err }

passportMod := auth.PassportModuleFactory(func(c *forest.Container) ([]auth.Strategy, error) {
	userRepo, err := forest.Resolve[*orm.Repository[User]](c)
	if err != nil {
		return nil, err
	}
	return []auth.Strategy{
		auth.NewLocalStrategy(auth.LocalStrategyConfig{
			UsernameField: "email",
			Validate: func(ctx *forest.Ctx, email, password string) (any, error) {
				u, err := userRepo.FindOne(ctx.Context(), "email = ?", email)
				if err != nil || !auth.VerifyPassword(password, u.PasswordHash) {
					return nil, forest.Unauthorized("invalid email or password")
				}
				return AuthUser{ID: strconv.FormatInt(u.ID, 10), Email: u.Email, Roles: []string{u.Role}}, nil
			},
		}),
		auth.NewJWTStrategy(auth.JWTStrategyConfig{
			Verifier: jwtSvc,
			Extractor: auth.ChainExtractors(
				auth.FromBearer(),
				auth.FromCookie("access_token"),
			),
			Validate: func(ctx *forest.Ctx, claims *auth.Claims) (any, error) {
				return AuthUser{ID: claims.Subject, Roles: claims.Roles, Scopes: claims.Scopes}, nil
			},
		}),
		auth.NewAPIKeyStrategy(auth.APIKeyStrategyConfig{
			HeaderName: "X-API-Key",
			Validate: func(ctx *forest.Ctx, key string) (any, error) {
				return verifyAPIKey(ctx.Context(), key)
			},
		}),
	}, nil
})
```

### Single-Strategy, Multi-Strategy Fallback & Optional Guards

```go
// Single strategy (default strategy is used if no name is passed):
r.POST("/login", c.Login).Guards(auth.AuthGuard("local"))

// Multi-strategy fallback: tries "jwt" first, falls back to "api-key":
r.GET("/projects", c.ListProjects).Guards(auth.AuthGuard("jwt", "api-key"))

// Optional auth: hydrates user if credentials are valid, allows anonymous requests through:
r.GET("/feed", c.PublicFeed).Guards(auth.OptionalAuthGuard("jwt"))

// In a handler using a strategy that returns AuthUser:
user, ok := auth.User[AuthUser](ctx)
strategyUsed := auth.AuthStrategyName(ctx) // e.g. "jwt" or "api-key"
```

---

## Built-In Passport Strategies & Token Types

### HS256 `*auth.JWT` & Asymmetric Ed25519 `*auth.EdDSAJWT`

Both `*auth.JWT` and `*auth.EdDSAJWT` implement `auth.TokenVerifier` and plug directly into `JWTStrategyConfig.Verifier`, `auth.VerifierGuard`, or `auth.OptionalJWTGuard`:

```go
// Symmetric HS256 JWT (monoliths / single service):
hsJWT, err := auth.NewJWT(auth.JWTConfig{
	Secret: os.Getenv("JWT_SECRET"),
	Issuer: "timber-api",
	TTL:    15 * time.Minute,
})
if err != nil { return err }
token, err := hsJWT.Sign(auth.Claims{Subject: "user-42", Roles: []string{"admin"}, Scopes: []string{"orders:write"}})

// Asymmetric Ed25519 (EdDSA) JWT (microservices: sign with private key, verify downstream with public key only):
// Load pub and priv from the configured key source.
signer, err := auth.NewEdDSAJWT(pub, priv, "auth-svc", 15*time.Minute)
if err != nil { return err }
verifierOnly, err := auth.NewEdDSAJWT(pub, nil, "auth-svc", 15*time.Minute)
if err != nil { return err }
```

### Composable `TokenExtractor`s

| Extractor | Source |
| --- | --- |
| `auth.FromBearer()` | `Authorization: Bearer <token>` |
| `auth.FromCookie("name")` | Named HTTP cookie |
| `auth.FromQuery("token")` | Query parameter. URLs can appear in access logs. |
| `auth.FromHeader("X-Token")` | Arbitrary HTTP header |
| `auth.ChainExtractors(ex1, ex2...)` | Returns the first non-empty token |

### Encrypted Cookie Sessions (`SessionManager` & `SessionStrategy`)

For anonymous data such as a draft itinerary, see [server-side browser sessions](/docs/security-auth/sessions). Keep sign-in, authorization and revocation in the authentication layer.

`SessionManager` encrypts the principal into an HTTP-only cookie. Use `Set` after login and `Clear` in a separate logout handler. If the application needs current account roles on every request, provide a deserializer that reads them from storage.

```go
sessions, err := auth.NewSessionManager(auth.SessionConfig{
	CookieName: "forest_session",
	Secret:     os.Getenv("SESSION_SECRET"),
	TTL:        24 * time.Hour,
	Secure:     true,
	SameSite:   http.SameSiteLaxMode,
})

if err != nil { return err }
// In the sign-in handler after successful authentication:
if err := sessions.Set(ctx, principal); err != nil { return err }
// In the sign-out handler:
sessions.Clear(ctx)

// Use as a Passport strategy (or standalone via sessions.Guard()):
sessionStrat := auth.NewSessionStrategy(sessions, nil) // strategy name defaults to "session"
```

### What happens after sign-out

`Clear` sends an expired cookie to the current browser. A saved copy of the original cookie can remain valid until it expires. For immediate revocation across devices, check server-side account state on each protected request. In a Passport deserializer, reload the account by `p.Subject` and reject disabled users or an outdated session version. The standalone `sessions.Guard()` reads the cookie directly.

This cookie holds identity and expiry. Form errors, previous input and one-time messages across redirects need separate storage. [Refresh tokens](/docs/security-auth/refresh-tokens) have their own revocation path. Clearing a browser cookie leaves those records untouched.

### OAuth2 + PKCE (S256) Social Login

Forest includes a pure-Go OAuth2 Authorization Code + **PKCE S256** strategy with signed stateless state cookies and presets for **Google**, **GitHub**, and **Discord**:

```go
googleStrat := auth.NewOAuth2Strategy(auth.GoogleOAuth2Config(
	os.Getenv("GOOGLE_CLIENT_ID"),
	os.Getenv("GOOGLE_CLIENT_SECRET"),
	"https://app.example.com/auth/google/callback",
	os.Getenv("OAUTH_STATE_SECRET"),
	func(ctx *forest.Ctx, profile *auth.OAuth2Profile) (any, error) {
		return findOrCreateUser(ctx.Context(), profile.Email, profile.Name)
	},
))
// Also available: auth.GitHubOAuth2Config(...) and auth.DiscordOAuth2Config(...)

// Register googleStrat in PassportModule, then mount GET /auth/google & GET /auth/google/callback:
auth.MountOAuth2Routes(r, "/auth", googleStrat, func(ctx *forest.Ctx) error {
	user, _ := auth.User[AuthUser](ctx)
	return ctx.OK(user)
})
```

### OpenID Connect / JWKS (`OIDCGuard`)

Create an OIDC verifier at startup with the issuer and client ID from your provider configuration. Handle discovery failures before registering the guard.

```go
oidcGuard, err := auth.OIDCGuard(ctx, "https://your-tenant.us.auth0.com/", "your-client-id")
if err != nil { return err }
r.GET("/me", c.Me).Guards(oidcGuard)
```

---

## Refresh Token Rotation & Reuse Detection

[Exercise a refresh token rotation](/docs/security-auth/refresh-tokens) and replay the old token.

`auth.RefreshTokenManager` returns an opaque value to the client and stores its hash with a `FamilyID`. Reuse can occur when two clients attempt renewal concurrently or a response is lost. When `Rotate` encounters an already-used token it requests family revocation and returns `auth.ErrRefreshTokenReused`. Instrument the store because this path ignores a revocation error.

```go
refreshMgr := auth.NewRefreshTokenManager(nil, 30*24*time.Hour) // pass custom RefreshTokenStore in production

// On login:
plainRefresh, _, err := refreshMgr.Issue(ctx, user.ID, map[string]any{"device": "web"})

// On POST /auth/refresh:
nextRefresh, rec, err := refreshMgr.Rotate(ctx, req.RefreshToken)
if errors.Is(err, auth.ErrRefreshTokenReused) {
	return forest.Unauthorized("refresh token already used, sign in again")
}
if errors.Is(err, auth.ErrRefreshTokenInvalid) {
	return forest.Unauthorized("invalid or expired refresh token")
}

if err != nil { return err }
// In the single-session logout handler:
if err := refreshMgr.Revoke(ctx, req.RefreshToken); err != nil { return err }
// In the separate all-device logout handler:
if err := refreshMgr.RevokeAll(ctx, user.ID); err != nil { return err }
```

---

## Authorization: RBAC, Scopes & CASL `Ability`

[Check access to a specific resource](/docs/security-auth/authorization).

### Roles & Scopes Guards

```go
// Requires at least one listed role:
r.DELETE("/users/:id", c.Delete).Guards(auth.AuthGuard("jwt"), auth.RolesGuard("admin"))

// Requires ALL listed OAuth/API scopes:
r.POST("/billing/refund", c.Refund).Guards(auth.AuthGuard("jwt"), auth.ScopesGuard("billing:write", "refunds:issue"))

// Requires AT LEAST ONE listed scope:
r.GET("/billing/invoices", c.List).Guards(auth.AuthGuard("jwt"), auth.AnyScopeGuard("billing:read", "billing:admin"))
```

### CASL-Style `Ability` & `PolicyGuard`

Combine role-based and attribute-based rules (where explicit `Deny` always takes precedence over `Allow`):

```go
ability := auth.NewAbility().
	Allow("admin", "manage", "*").
	Allow("editor", "update", "article", func(p *auth.Principal, target any) bool {
		art, ok := target.(Article)
		return ok && art.AuthorID == p.Subject
	}).
	Deny("editor", "delete", "article")

// Route-level guard:
r.DELETE("/articles/:id", c.Delete).
	Guards(auth.AuthGuard("jwt"), ability.Guard("delete", "article"))

// Resource-level ABAC check inside a handler or PolicyGuard:
r.PUT("/articles/:id", c.Update).
	Guards(auth.AuthGuard("jwt"), auth.PolicyGuard(func(ctx *forest.Ctx, p *auth.Principal) (bool, error) {
		art, err := articleRepo.FindByID(ctx.Context(), ctx.Param("id"))
		if err != nil {
			return false, forest.NotFound("article not found")
		}
		return ability.Can(p, "update", "article", *art), nil
	}))
```

---

## Encryption (`auth.Cipher`) & Password Hashing

### AES-256-GCM with Key Rotation & AAD

```go
// Pass a 32-byte primary key + optional retired keys for zero-downtime rotation:
c, err := auth.NewCipher(currentKey32, previousKey32)
// Or derive keys from passphrases:
// c, err := auth.NewCipherFromSecret(os.Getenv("APP_KEY"), os.Getenv("PREV_APP_KEY"))

sealed, err := c.EncryptString("ssn:123-45-6789", []byte("tenant:42"))
plain, err := c.DecryptString(sealed, []byte("tenant:42"))
```

### PBKDF2-HMAC-SHA256 Passwords & Crypto Helpers

```go
// Forest uses 210,000 iterations and a random 16-byte salt.
hash, err := auth.HashPassword(plaintext)
if err != nil { return err }
valid := auth.VerifyPassword(plaintext, hash)

// HMAC-SHA256 & CSPRNG tokens:
sig := auth.SignHMAC(secret, payload)
ok := auth.VerifyHMAC(secret, payload, sig)
apiKey, err := auth.GenerateToken(32)
```

---

## HTTP Hardening: `Helmet`, Dynamic `CORS`, `CSRF` & Multi-Tier `Throttle`

```go
rlStore := auth.NewRedisRateLimitStore(redisClient, "myapp:rl:")

app.Use(
	forest.Recover(app.Logger()),
	forest.RequestID(),

	// 1. Comprehensive security headers (CSP, HSTS, COOP, CORP, Permissions-Policy, X-Frame-Options)
	forest.Helmet(forest.DefaultHelmetConfig()),

	// 2. Look up the entire origin in the application’s allowed origin set.
	forest.CORS(forest.CORSConfig{
		AllowOriginFunc: func(origin string) bool {
			return origin == "https://app.example.com" || origin == "https://admin.example.com"
		},
		AllowCredentials: true,
		MaxAge:           12 * time.Hour,
	}),

	// 3. HMAC-signed Double-Submit Cookie CSRF protection for browser sessions
	forest.CSRF(forest.CSRFConfig{
		Secret:      os.Getenv("CSRF_SECRET"),
		Secure:      true,
		ExemptPaths: []string{"/webhooks/", "/api/public/"},
	}),

	// 4. Multi-tier distributed rate limiting (burst + sustained window)
	forest.Throttle(
		forest.ThrottleTier{Name: "burst", Limit: 20, Window: 10 * time.Second, Store: rlStore},
		forest.ThrottleTier{Name: "sustained", Limit: 300, Window: time.Minute, Store: rlStore},
	),
)
```

### Send a browser mutation

First make a safe request such as `GET /settings` through the CSRF middleware. It sets the `forest_csrf` cookie and exposes the token as `forest.CSRFToken(ctx)`. Keep that cookie and echo the token in the `X-CSRF-Token` header on the next mutation. A hidden form field alone will produce a 403. A page can supply the token to a same-origin request through a template value.

```javascript
const response = await fetch('/settings', {
  method: 'POST',
  headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': token },
  body: JSON.stringify({ alerts: true })
})
```

Here `token` is the value from the safe request. Confirm that a missing header is rejected before the settings handler runs. Set the same `CSRF_SECRET` on all replicas. With an empty secret each process creates its own key, so a different replica can reject a valid browser request. The example sets `Secure`, so use HTTPS.

### Choose the rate-limit key

By default `RateLimit` and `Throttle` call `ctx.ClientIP()`. On v0.8.0 that lookup accepts `X-Forwarded-For` and `X-Real-IP` from any peer. The current checkout uses the direct peer by default. Behind a load balancer, [configure trusted proxies](/docs/http-controllers/http-engines#configure-trusted-proxies-and-client-ip-resolution) before turning on per-client quotas. Otherwise all clients behind one proxy can share its limit. At the edge, enforce accepted hosts, replace untrusted forwarding headers and restrict direct access to the application. For an authenticated quota, use a `KeyFunc` based on an identity established before the limit runs. Keep an independent limit on unauthenticated sign-in attempts.

Use `forest.ThrottleGuard(...)` to apply limits to an individual route or GraphQL operation. From a checkout, run `go test . -run TestHelmetDynamicCORSCSRFAndMultiTierThrottle -v` to see accepted and rejected requests.
