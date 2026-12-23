package auth_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/e2e"
	foresttest "github.com/nuulabhq/goforest/testing"
)

func TestAES256GCMKeyRotationHMACAndEdDSAJWT(t *testing.T) {
	// 1. AES-256-GCM encrypt/decrypt + AAD + key rotation
	cOld, err := auth.NewCipherFromSecret("old-forest-master-key-v1-secret")
	if err != nil {
		t.Fatalf("NewCipherFromSecret old: %v", err)
	}
	sealed, err := cOld.EncryptString("top-secret-api-token", []byte("tenant:42"))
	if err != nil {
		t.Fatalf("EncryptString: %v", err)
	}

	// Wrong AAD must fail authentication
	if _, err := cOld.DecryptString(sealed, []byte("tenant:99")); err == nil {
		t.Fatalf("expected AAD mismatch to fail decryption")
	}

	// Rotated cipher with new primary key + old fallback key decrypts legacy ciphertext cleanly
	cRotated, err := auth.NewCipherFromSecret("new-forest-master-key-v2-secret", "old-forest-master-key-v1-secret")
	if err != nil {
		t.Fatalf("NewCipherFromSecret rotated: %v", err)
	}
	plain, err := cRotated.DecryptString(sealed, []byte("tenant:42"))
	if err != nil || plain != "top-secret-api-token" {
		t.Fatalf("rotated DecryptString: got %q err=%v", plain, err)
	}

	// 2. HMAC & random token
	tok, err := auth.GenerateToken(32)
	if err != nil || len(tok) < 40 {
		t.Fatalf("GenerateToken: %q err=%v", tok, err)
	}
	sig := auth.SignHMAC([]byte("hmac-secret"), []byte("payload"))
	if !auth.VerifyHMAC([]byte("hmac-secret"), []byte("payload"), sig) {
		t.Fatalf("expected VerifyHMAC true")
	}
	if auth.VerifyHMAC([]byte("hmac-secret"), []byte("tampered"), sig) {
		t.Fatalf("expected VerifyHMAC false on tampered payload")
	}

	// 3. Asymmetric Ed25519 (EdDSA) JWT: signer issues, verify-only downstream service verifies
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	issuer, err := auth.NewEdDSAJWT(pub, priv, "forest-auth", time.Hour)
	if err != nil {
		t.Fatalf("NewEdDSAJWT issuer: %v", err)
	}
	verifier, err := auth.NewEdDSAJWT(pub, nil, "forest-auth", time.Hour)
	if err != nil {
		t.Fatalf("NewEdDSAJWT verifier: %v", err)
	}
	signed, err := issuer.Sign(auth.Claims{Subject: "u_ed", Roles: []string{"editor"}, Scopes: []string{"posts:write"}})
	if err != nil {
		t.Fatalf("EdDSA Sign: %v", err)
	}
	claims, err := verifier.Verify(signed)
	if err != nil || claims.Subject != "u_ed" {
		t.Fatalf("EdDSA Verify: %+v err=%v", claims, err)
	}
	if _, err := verifier.Sign(auth.Claims{Subject: "nope"}); err == nil {
		t.Fatalf("expected verify-only EdDSAJWT to refuse signing")
	}
}

func TestSessionsBasicOptionalScopesAndCASLAbility(t *testing.T) {
	sessMgr, err := auth.NewSessionManager(auth.SessionConfig{
		Secret: "forest-session-secret-key-32bytes!",
		TTL:    time.Hour,
	})
	if err != nil {
		t.Fatalf("NewSessionManager: %v", err)
	}

	jwtSvc, _ := auth.NewJWT(auth.JWTConfig{Secret: "forest-jwt-secret-key-32bytes-!!", Issuer: "forest", TTL: time.Hour})
	editorTok, _ := jwtSvc.Sign(auth.Claims{Subject: "u_edit", Roles: []string{"editor"}, Scopes: []string{"articles:read", "articles:write"}})
	readerTok, _ := jwtSvc.Sign(auth.Claims{Subject: "u_read", Roles: []string{"viewer"}, Scopes: []string{"articles:read"}})

	// CASL-style Ability with ABAC ownership condition + explicit Deny
	type Article struct{ OwnerID string }
	ability := auth.NewAbility().
		Allow("admin", "manage", "*").
		Allow("editor", "update", "article", func(p *auth.Principal, target any) bool {
			art, ok := target.(Article)
			return ok && art.OwnerID == p.Subject
		}).
		Deny("viewer", "delete", "*")

	if !ability.Can(&auth.Principal{Subject: "u_edit", Roles: []string{"editor"}}, "update", "article", Article{OwnerID: "u_edit"}) {
		t.Fatalf("expected editor to update own article")
	}
	if ability.Can(&auth.Principal{Subject: "u_edit", Roles: []string{"editor"}}, "update", "article", Article{OwnerID: "someone_else"}) {
		t.Fatalf("expected editor denied updating another user's article")
	}

	ctrl := &secDemoCtrl{sess: sessMgr, jwt: jwtSvc, ability: ability}
	app := forest.New([]*forest.Module{forest.NewModule("sec").Controllers(ctrl)})

	// 1. Live cookie session E2E (login -> encrypted HttpOnly cookie -> protected route -> logout)
	suite := e2e.Start(t, app)
	suite.Get("/me").Do().ExpectStatus(http.StatusUnauthorized)
	suite.Post("/login").Do().ExpectOK()
	suite.Get("/me").Do().ExpectOK().ExpectJSONPath("$.sub", "sess_user")
	suite.Post("/logout").Do().ExpectNoContent()
	suite.Get("/me").Do().ExpectStatus(http.StatusUnauthorized)

	// 2. ScopesGuard, OptionalJWTGuard, BasicAuthGuard, and PolicyGuard
	ta := foresttest.New(t, []*forest.Module{forest.NewModule("sec").Controllers(ctrl)})

	ta.Get("/public").Do().ExpectStatus(http.StatusOK).ExpectBodyContains(`"sub":"anon"`)
	ta.Get("/public").Bearer(readerTok).Do().ExpectStatus(http.StatusOK).ExpectBodyContains(`"sub":"u_read"`)

	ta.Post("/articles").Bearer(readerTok).Do().ExpectStatus(http.StatusForbidden)
	ta.Post("/articles").Bearer(editorTok).Do().ExpectStatus(http.StatusOK)

	basicCreds := base64.StdEncoding.EncodeToString([]byte("lumberjack:pinecone"))
	ta.Get("/basic").Do().ExpectStatus(http.StatusUnauthorized)
	ta.Get("/basic").Header("Authorization", "Basic "+basicCreds).Do().ExpectStatus(http.StatusOK)
}

type secDemoCtrl struct {
	sess    *auth.SessionManager
	jwt     *auth.JWT
	ability *auth.Ability
}

func (c *secDemoCtrl) Routes(r *forest.Router) {
	r.POST("/login", func(ctx *forest.Ctx) error {
		if err := c.sess.Set(ctx, auth.Principal{Subject: "sess_user", Roles: []string{"member"}}); err != nil {
			return err
		}
		return ctx.OK(map[string]bool{"ok": true})
	})
	r.POST("/logout", func(ctx *forest.Ctx) error {
		c.sess.Clear(ctx)
		return ctx.NoContent()
	})
	r.GET("/me", func(ctx *forest.Ctx) error {
		p, _ := auth.PrincipalFromCtx(ctx)
		return ctx.OK(map[string]string{"sub": p.Subject})
	}).Guards(c.sess.Guard())

	r.GET("/public", func(ctx *forest.Ctx) error {
		sub := "anon"
		if p, ok := auth.PrincipalFromCtx(ctx); ok {
			sub = p.Subject
		}
		return ctx.OK(map[string]string{"sub": sub})
	}).Guards(auth.OptionalJWTGuard(c.jwt))

	r.POST("/articles", func(ctx *forest.Ctx) error {
		return ctx.OK(map[string]bool{"created": true})
	}).Guards(auth.JWTGuard(c.jwt), auth.ScopesGuard("articles:write"))

	r.GET("/basic", func(ctx *forest.Ctx) error {
		return ctx.OK(map[string]bool{"ok": true})
	}).Guards(auth.BasicAuthGuard(func(_ *forest.Ctx, user, pass string) (*auth.Principal, bool) {
		if user == "lumberjack" && auth.ConstantTimeEqual(pass, "pinecone") {
			return &auth.Principal{Subject: user}, true
		}
		return nil, false
	}))
}
