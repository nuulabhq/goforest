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

func TestPathCapturesAcrossVersionPrefixesAndClones(t *testing.T) {
	app := forest.New(nil, forest.WithHealthCheck(false), forest.WithGlobalPrefix("/api"), forest.WithVersioning(forest.VersioningConfig{Type: forest.VersionURI, Prefix: "v"}))
	defer app.Close(t.Context())
	app.Router().GET("/街/:tenant/teams/{team}/*rest", func(c *forest.Ctx) error {
		req := c.Request()
		for _, key := range []string{"tenant", "team", "rest"} {
			if req.PathValue(key) != c.Param(key) {
				t.Errorf("mismatched %s", key)
			}
			req.SetPathValue(key, "middleware")
		}
		clone := c.CloneWith(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
		if clone.Param("foreign") != "" || clone.RoutePath() != c.RoutePath() {
			t.Fatal("lost route scope")
		}
		return c.Text(200, clone.Param("tenant")+"|"+clone.Param("team")+"|"+clone.Param("rest"))
	}).Versions("1", "2026", forest.VersionNeutral)
	for _, tc := range []struct{ path, want string }{
		{"/api/v1/街/cedar/teams/a/logs/old/", "cedar|a|logs/old"},
		{"/api/v2026/街/birch/teams/b", "birch|b|"},
		{"/api/街/oak/teams/c/a//b", "oak|c|a//b"},
		{"/api/街//teams/c/", "|c|"},
	} {
		req := httptest.NewRequest("GET", tc.path, nil)
		req.SetPathValue("foreign", "unrelated")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		if w.Code != 200 || w.Body.String() != tc.want {
			t.Errorf("%s: got %d %q, want %q", tc.path, w.Code, w.Body.String(), tc.want)
		}
	}
}

func TestPathCapturesAfterBacktracking(t *testing.T) {
	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(t.Context())
	r := app.Router()
	r.GET("/files/current/summary", func(c *forest.Ctx) error { return c.Text(200, "static") })
	r.GET("/files/:id/history/:id", func(c *forest.Ctx) error { return c.Text(200, c.Param("id")+"|"+c.Request().PathValue("id")) })
	r.GET("/files/*path", func(c *forest.Ctx) error { return c.Text(200, c.Param("path")+"|"+c.Param("id")) })
	for path, want := range map[string]string{
		"/files/current/summary":    "static",
		"/files/current/history/42": "42|42",
		"/files/current/other":      "current/other|",
		"/files":                    "|",
	} {
		w := httptest.NewRecorder()
		app.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || w.Body.String() != want {
			t.Errorf("%s: got %d %q, want %q", path, w.Code, w.Body.String(), want)
		}
	}
}
