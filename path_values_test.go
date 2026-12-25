package forest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nuulabhq/goforest"
)

func TestMatchedRouteOwnsPathValues(t *testing.T) {
	app := forest.New(nil, forest.WithHealthCheck(false), forest.WithGlobalPrefix("/api"))
	defer app.Close(t.Context())
	r := app.Router().Group("/files")
	// These parameters occupy the same trie nodes but have different meanings.
	r.GET("/:account/*path", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.PathValue("account")+":"+r.PathValue("path"))
	}))
	r.POST("/{tenant}/*object", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.PathValue("tenant")+":"+r.PathValue("object"))
	}).Guards(forest.GuardFunc(func(c *forest.Ctx) (bool, error) {
		return c.Param("tenant") == "sierra" && c.Request().PathValue("tenant") == c.Param("tenant") && c.Param("account") == "" && c.Request().PathValue("path") == "", nil
	}))
	r.GET("/:org/settings", func(c *forest.Ctx) error {
		return c.Text(http.StatusOK, c.Param("org")+":"+c.Request().PathValue("org"))
	})
	for _, tc := range []struct{ method, path, want string }{
		{"GET", "/api/files/cedar/maps/topo.svg", "cedar:maps/topo.svg"},
		{"GET", "/api/files/cedar", "cedar:"},
		{"POST", "/api/files/sierra/maps/key", "sierra:maps/key"},
		{"POST", "/api/files/sierra", "sierra:"},
		{"GET", "/api/files/oak/settings", "oak:oak"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rr := httptest.NewRecorder()
		app.ServeHTTP(rr, req)
		if rr.Code != 200 || rr.Body.String() != tc.want {
			t.Errorf("%s %s returned %d %q, want %q", tc.method, tc.path, rr.Code, rr.Body.String(), tc.want)
		}
	}
}

func TestTenantSessionUsesMatchedTenant(t *testing.T) {
	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(t.Context())
	type user struct{ org string }
	app.Router().GET("/orgs/:tenant/documents/{id}", func(w http.ResponseWriter, r *http.Request) {
		_, err := forest.TenantSession(r, "tenant", func(key string) (user, bool) { return user{"red"}, key == "Bearer valid" }, func(u user) string { return u.org })
		if err != nil {
			w.WriteHeader(err.Status)
			return
		}
		fmt.Fprint(w, r.PathValue("id"))
	})
	for _, tc := range []struct {
		org, key string
		status   int
	}{
		{"blue", "", 401}, {"blue", "Bearer valid", 404}, {"red", "Bearer valid", 200},
	} {
		rr := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/orgs/"+tc.org+"/documents/d1?tenant=red", nil)
		req.SetPathValue("tenant", "red")
		req.Header.Set("X-Tenant", "red")
		req.Header.Set("Authorization", tc.key)
		app.ServeHTTP(rr, req)
		if rr.Code != tc.status || tc.status == 200 && rr.Body.String() != "d1" {
			t.Errorf("%v: %d, %q", tc, rr.Code, rr.Body.String())
		}
	}
}
