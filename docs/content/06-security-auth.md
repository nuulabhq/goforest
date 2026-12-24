# Security, Auth & Passport

Forest combines a **pure-Go Passport authentication framework** (`github.com/nuulabhq/goforest/auth`) with **production HTTP security middleware** (`Helmet`, dynamic `CORS`, `CSRF`, and multi-tier `Throttle`) — zero CGO and zero external auth SDK lock-in.

---

## Pure-Go Passport (`PassportModule` & `AuthGuard`)

Register one or more named strategies with `auth.PassportModule` (or `auth.PassportModuleFactory` when strategies need DI dependencies like an ORM repository):

```go
type AuthUser struct {
	ID    string
	Email string
	Roles []string
}

// Implement auth.PrincipalProvider so RolesGuard, ScopesGuard & PolicyGuard work seamlessly.
func (u AuthUser) ToPrincipal() *auth.Principal {
	return &auth.Principal{Subject: u.ID, Roles: u.Roles}
}

jwtSvc, _ := auth.NewJWT(auth.JWTConfig{
	Secret: os.Getenv("JWT_SECRET"),
	Issuer: "timber-api",
	TTL:    15 * time.Minute,
})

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
				return AuthUser{ID: claims.Subject, Roles: claims.Roles}, nil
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

// Retrieve the typed hydrated user & winning strategy inside any handler:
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
	Secret: "a-strong-32-byte-secret-key-here",
	Issuer: "timber-api",
	TTL:    15 * time.Minute,
})
token, err := hsJWT.Sign(auth.Claims{Subject: "user-42", Roles: []string{"admin"}, Scopes: []string{"orders:write"}})

// Asymmetric Ed25519 (EdDSA) JWT (microservices: sign with private key, verify downstream with public key only):
pub, priv, _ := ed25519.GenerateKey(rand.Reader)
signer, _ := auth.NewEdDSAJWT(pub, priv, "auth-svc", 15*time.Minute)
verifierOnly, _ := auth.NewEdDSAJWT(pub, nil, "auth-svc", 15*time.Minute)
```

### Composable `TokenExtractor`s

| Extractor | Source |
| --- | --- |
| `auth.FromBearer()` | `Authorization: Bearer <token>` |
| `auth.FromCookie("name")` | Named HTTP cookie |
| `auth.FromQuery("token")` | Query parameter (handy for WebSockets / SSE) |
| `auth.FromHeader("X-Token")` | Arbitrary HTTP header |
| `auth.ChainExtractors(ex1, ex2...)` | Returns the first non-empty token |

### Encrypted Cookie Sessions (`SessionManager` & `SessionStrategy`)

`SessionManager` seals `auth.Principal` payloads inside tamper-proof **AES-256-GCM encrypted `HttpOnly` cookies** — zero server-side session store required:

```go
sessions, err := auth.NewSessionManager(auth.SessionConfig{
	CookieName: "forest_session",
	Secret:     os.Getenv("SESSION_SECRET"),
	TTL:        24 * time.Hour,
	Secure:     true,
	SameSite:   http.SameSiteLaxMode,
})

// Set / clear on login / logout:
_ = sessions.Set(ctx, auth.Principal{Subject: "user-42", Roles: []string{"member"}})
sessions.Clear(ctx)

// Use as a Passport strategy (or standalone via sessions.Guard()):
sessionStrat := auth.NewSessionStrategy(sessions, nil) // strategy name defaults to "session"
```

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

Verify JWTs issued by Auth0, Clerk, Okta, Cognito, Google, or Keycloak with automatic OIDC discovery and JWKS verification:

```go
oidcGuard, err := auth.OIDCGuard(ctx, "https://your-tenant.us.auth0.com/", "your-client-id")
r.GET("/me", c.Me).Guards(oidcGuard)
```

---

## Refresh Token Rotation & Reuse Detection

`auth.RefreshTokenManager` issues opaque SHA-256-hashed refresh tokens grouped by `FamilyID`. If a previously rotated token is replayed (indicating theft), `Rotate` **immediately revokes the entire token family** and returns `auth.ErrRefreshTokenReused`:

```go
refreshMgr := auth.NewRefreshTokenManager(nil, 30*24*time.Hour) // pass custom RefreshTokenStore in production

// On login:
plainRefresh, _, err := refreshMgr.Issue(ctx, user.ID, map[string]any{"device": "web"})

// On POST /auth/refresh:
nextRefresh, rec, err := refreshMgr.Rotate(ctx, req.RefreshToken)
if errors.Is(err, auth.ErrRefreshTokenReused) {
	return forest.Unauthorized("refresh token reuse detected; please sign in again")
}
if errors.Is(err, auth.ErrRefreshTokenInvalid) {
	return forest.Unauthorized("invalid or expired refresh token")
}

// Single-session or all-device logout:
_ = refreshMgr.Revoke(ctx, req.RefreshToken)
_ = refreshMgr.RevokeAll(ctx, user.ID)
```

---

## Authorization: RBAC, Scopes & CASL `Ability`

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
// 210,000 iterations + random 16-byte salt (OWASP recommendation, 100% pure Go):
hash, err := auth.HashPassword(plaintext)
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

	// 2. Dynamic CORS (supports AllowOriginFunc for wildcard subdomains & multi-tenant allow-lists)
	forest.CORS(forest.CORSConfig{
		AllowOrigins: []string{"https://app.example.com"},
		AllowOriginFunc: func(origin string) bool {
			return strings.HasSuffix(origin, ".example.com")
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

> **Tip:** `forest.ThrottleGuard(...)` exposes the exact same multi-tier rate limiter as a `forest.Guard`, so you can apply per-endpoint or per-GraphQL-operation rate limits (e.g. `5 req/min` on `POST /auth/login` or expensive GraphQL mutations).
