package auth_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	foresttest "github.com/nuulabhq/goforest/testing"
)

func TestJWTPasswordAndRBACGuards(t *testing.T) {
	hash, err := auth.HashPassword("super-secret-lumberjack")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !auth.VerifyPassword("super-secret-lumberjack", hash) {
		t.Fatalf("expected password verification to pass")
	}
	if auth.VerifyPassword("wrong-password", hash) {
		t.Fatalf("expected wrong password to fail")
	}

	jwtSvc, err := auth.NewJWT(auth.JWTConfig{
		Secret: "forest-super-secret-signing-key-32",
		Issuer: "forest",
		TTL:    time.Hour,
	})
	if err != nil {
		t.Fatalf("NewJWT: %v", err)
	}

	adminTok, err := jwtSvc.Sign(auth.Claims{Subject: "u1", Roles: []string{"admin"}})
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	memberTok, err := jwtSvc.Sign(auth.Claims{Subject: "u2", Roles: []string{"member"}})
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	mod := forest.NewModule("admin").
		Controllers(&adminCtrl{jwt: jwtSvc})

	ta := foresttest.New(t, []*forest.Module{mod})

	ta.Get("/secret").Do().ExpectStatus(http.StatusUnauthorized)
	ta.Get("/secret").Bearer(memberTok).Do().ExpectStatus(http.StatusForbidden)
	ta.Get("/secret").Bearer(adminTok).Do().
		ExpectStatus(http.StatusOK).
		ExpectBodyContains(`"sub":"u1"`)
}

type adminCtrl struct{ jwt *auth.JWT }

func (c *adminCtrl) Routes(r *forest.Router) {
	r.GET("/secret", func(ctx *forest.Ctx) error {
		p, _ := auth.PrincipalFromCtx(ctx)
		return ctx.OK(map[string]any{"sub": p.Subject})
	}).Guards(auth.JWTGuard(c.jwt), auth.RolesGuard("admin"))
}
