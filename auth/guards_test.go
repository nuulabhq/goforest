package auth_test

import (
	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	foresttest "github.com/nuulabhq/goforest/testing"
	"testing"
)

func TestTenantGuardWithOwnershipAndRoles(t *testing.T) {
	jwt, err := auth.NewJWT(auth.JWTConfig{Secret: "test-only-signing-key"})
	if err != nil {
		t.Fatal(err)
	}
	token := func(tenant any, role string) string {
		t.Helper()
		s, err := jwt.Sign(auth.Claims{Subject: "user", Roles: []string{role}, Meta: map[string]any{"org_id": tenant}})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	owners := map[string]string{"oak": "west", "elm": "east"}
	checkOwner := auth.PolicyGuard(func(ctx *forest.Ctx, p *auth.Principal) (bool, error) {
		if owners[ctx.Param("id")] != p.Meta["org_id"] {
			return false, forest.NotFound("not found")
		}
		return true, nil
	})
	ctrl := forest.ControllerFunc(func(r *forest.Router) {
		r.Guards(auth.JWTGuard(jwt), auth.TenantGuard("org", "org_id"))
		r.GET("/orgs/:org", func(ctx *forest.Ctx) error {
			return ctx.OK(ctx.Param("org"))
		})
		r.DELETE("/orgs/:org/:id", func(ctx *forest.Ctx) error {
			return ctx.NoContent()
		}).Guards(checkOwner, auth.RolesGuard("admin"))
	})
	app := foresttest.New(t, []*forest.Module{forest.NewModule("orgs").Controllers(ctrl)})
	admin := token("west", "admin")
	viewer := token("west", "viewer")
	app.Get("/orgs/west").Bearer(viewer).Do().ExpectStatus(200)
	app.Get("/orgs/east").Bearer(admin).Header("X-Tenant", "east").Do().ExpectStatus(404)
	app.Get("/orgs/west").Bearer(token(nil, "admin")).Do().ExpectStatus(404)
	app.Get("/orgs/42").Bearer(token(42, "admin")).Do().ExpectStatus(404)
	app.Delete("/orgs/west/oak").Header("X-Tenant", "west").Do().ExpectStatus(401)
	app.Delete("/orgs/east/elm").Bearer(admin).Header("X-Tenant", "east").Do().ExpectStatus(404)
	app.Delete("/orgs/west/elm").Bearer(admin).Do().ExpectStatus(404)
	app.Delete("/orgs/west/unknown").Bearer(viewer).Do().ExpectStatus(404)
	app.Delete("/orgs/west/oak").Bearer(viewer).Header("X-Role", "admin").Do().ExpectStatus(403)
	app.Delete("/orgs/west/oak").Bearer(admin).Do().ExpectStatus(204)
}
