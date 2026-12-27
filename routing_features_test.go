package forest_test

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
)

/* ───────────────────────── 1. Named Routes & Escaped Reverse URLs ───────────────────────── */

func TestNamedRoutesAndSafeEscapedURLs(t *testing.T) {
	app := forest.New(nil, forest.WithHealthCheck(false), forest.WithGlobalPrefix("/api"))
	defer app.Close(t.Context())

	r := app.Router()
	r.GET("/parks/featured", func(c *forest.Ctx) error {
		return c.Text(http.StatusOK, "featured")
	}).Name("parks.featured")

	r.GET("/街/:trail/notes/{note}", func(c *forest.Ctx) error {
		return c.Text(http.StatusOK, c.Param("trail")+"|"+c.Param("note"))
	}).Name("trails.note")

	assets := r.Group("/assets").NamePrefix("assets.")
	assets.GET("/:bucket/*filepath", func(c *forest.Ctx) error {
		return c.Text(http.StatusOK, c.Param("bucket")+"|"+c.Param("filepath"))
	}).Name("download")

	r.GET("/files/:id/revisions/:id", func(c *forest.Ctx) error {
		return c.Text(http.StatusOK, c.Param("id"))
	}).Name("files.rev")

	r.GET("/links", func(c *forest.Ctx) error {
		rel, err := c.URL("trails.note", map[string]string{
			"trail": "cedar ridge",
			"note":  "café?v=1#top",
		})
		if err != nil {
			return err
		}
		abs, err := c.AbsoluteURL("parks.featured", nil, forest.WithURLQueryParam("ref", "a b&c=1"))
		if err != nil {
			return err
		}
		return c.OK(map[string]string{"rel": rel, "abs": abs})
	}).Name("links.index")

	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// Static route URL.
	got, err := app.URL("parks.featured", nil)
	if err != nil || got != "/api/parks/featured" {
		t.Fatalf("parks.featured: got %q, err=%v", got, err)
	}

	// Spaces, Unicode, and reserved characters (?, #, %, ;, +, CRLF).
	escaped, err := app.URL("trails.note", map[string]string{
		"trail": "cedar ridge 100%",
		"note":  "松 café?x=1#frag;raw\r\n",
	})
	if err != nil {
		t.Fatalf("trails.note: %v", err)
	}
	wantEscaped := "/api/%E8%A1%97/cedar%20ridge%20100%25/notes/%E6%9D%BE%20caf%C3%A9%3Fx=1%23frag%3Braw%0D%0A"
	if escaped != wantEscaped {
		t.Fatalf("escaped URL:\n got: %q\nwant: %q", escaped, wantEscaped)
	}
	if strings.ContainsAny(escaped, " \r\n?#") {
		t.Fatalf("escaped URL leaked unescaped reserved/whitespace chars: %q", escaped)
	}

	// Reject "/" in single-segment params and "." / ".." segments (single & wildcard).
	for _, tc := range []struct {
		name   string
		params map[string]string
	}{
		{"trails.note", map[string]string{"trail": "a/b", "note": "ok"}},
		{"trails.note", map[string]string{"trail": "ok", "note": "松/café"}},
		{"trails.note", map[string]string{"trail": ".", "note": "ok"}},
		{"trails.note", map[string]string{"trail": "..", "note": "ok"}},
		{"trails.note", map[string]string{"trail": "ok", "note": ".."}},
		{"assets.download", map[string]string{"bucket": "pine", "filepath": "../secret.txt"}},
		{"assets.download", map[string]string{"bucket": "pine", "filepath": "winter/../north.svg"}},
		{"assets.download", map[string]string{"bucket": "pine", "filepath": "winter/./north.svg"}},
		{"assets.download", map[string]string{"bucket": "pine", "filepath": "."}},
		{"assets.download", map[string]string{"bucket": "pine", "filepath": ".."}},
	} {
		if u, err := app.URL(tc.name, tc.params); !errors.Is(err, forest.ErrInvalidRouteParam) {
			t.Fatalf("URL(%q, %v) = (%q, %v), want ErrInvalidRouteParam", tc.name, tc.params, u, err)
		}
	}

	// HTTP round-trip for spaces, Unicode, ?, #, %, ;, +.
	rtURL, err := app.URL("trails.note", map[string]string{
		"trail": "cedar ridge+1 100%",
		"note":  "日本語?q=1#sec;ok",
	})
	if err != nil {
		t.Fatalf("rtURL: %v", err)
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, rtURL, nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "cedar ridge+1 100%|日本語?q=1#sec;ok" {
		t.Fatalf("round-trip %q: status=%d body=%q", rtURL, rec.Code, rec.Body.String())
	}

	// Wildcard with spaces, Unicode, and reserved chars (valid multi-segment path).
	wildURL, err := app.URL("assets.download", map[string]string{
		"bucket":   "my bucket",
		"filepath": "winter 2026/north#1/地図?v=2.svg",
	})
	if err != nil {
		t.Fatalf("assets.download: %v", err)
	}
	wantWild := "/api/assets/my%20bucket/winter%202026/north%231/%E5%9C%B0%E5%9B%B3%3Fv=2.svg"
	if wildURL != wantWild {
		t.Fatalf("wildURL:\n got: %q\nwant: %q", wildURL, wantWild)
	}
	wildRec := httptest.NewRecorder()
	app.ServeHTTP(wildRec, httptest.NewRequest(http.MethodGet, wildURL, nil))
	if wildRec.Code != http.StatusOK || wildRec.Body.String() != "my bucket|winter 2026/north#1/地図?v=2.svg" {
		t.Fatalf("wildcard round-trip %q: status=%d body=%q", wildURL, wildRec.Code, wildRec.Body.String())
	}
	// Empty / omitted wildcard omits trailing segment cleanly.
	emptyWild, err := app.URL("assets.download", map[string]string{"bucket": "pine"})
	if err != nil || emptyWild != "/api/assets/pine" {
		t.Fatalf("emptyWild: %q err=%v", emptyWild, err)
	}
	// Repeated param fills both slots.
	revURL, err := app.URL("files.rev", map[string]string{"id": "v 1"})
	if err != nil || revURL != "/api/files/v%201/revisions/v%201" {
		t.Fatalf("revURL: %q err=%v", revURL, err)
	}

	// Base URL + query + fragment.
	full, err := app.URL("parks.featured", nil,
		forest.WithURLBase("https://parks.example.com:8443/sub"),
		forest.WithURLQuery(url.Values{"tag": {"pine & oak"}}),
		forest.WithURLQueryParam("page", "2"),
		forest.WithURLFragment("top section"),
	)
	if err != nil {
		t.Fatalf("full URL: %v", err)
	}
	if full != "https://parks.example.com:8443/sub/api/parks/featured?page=2&tag=pine+%26+oak#top%20section" {
		t.Fatalf("full URL = %q", full)
	}

	// URLFor uses request TLS + Host directly (never unverified URL.Scheme or forwarded headers).
	req := httptest.NewRequest(http.MethodGet, "https://internal.local/links", nil)
	req.Host = "parks.example.com"
	req.TLS = nil // plaintext connection despite https URL.Scheme!
	req.Header.Set("X-Forwarded-Host", "evil.example.com")
	req.Header.Set("X-Forwarded-Proto", "https")
	absPlain, err := app.URLFor(req, "parks.featured", nil)
	if err != nil || absPlain != "http://parks.example.com/api/parks/featured" {
		t.Fatalf("URLFor without TLS must not trust URL.Scheme: got %q err=%v", absPlain, err)
	}
	req.TLS = &tls.ConnectionState{}
	absFor, err := app.URLFor(req, "parks.featured", nil)
	if err != nil || absFor != "https://parks.example.com/api/parks/featured" {
		t.Fatalf("URLFor with TLS: %q err=%v", absFor, err)
	}

	// Ctx.AbsoluteURL also ignores unverified URL.Scheme when r.TLS == nil.
	reqPlainAPI := httptest.NewRequest(http.MethodGet, "https://internal.local/api/links", nil)
	reqPlainAPI.Host = "parks.example.com"
	reqPlainAPI.TLS = nil
	plainRec := httptest.NewRecorder()
	app.ServeHTTP(plainRec, reqPlainAPI)
	if plainRec.Code != http.StatusOK || !strings.Contains(plainRec.Body.String(), `"http://parks.example.com/api/parks/featured?ref=a+b%26c%3D1"`) {
		t.Fatalf("Ctx.AbsoluteURL without TLS must use http: %d %s", plainRec.Code, plainRec.Body.String())
	}

	// Ctx.URL and Ctx.AbsoluteURL inside handler.
	reqAPI := httptest.NewRequest(http.MethodGet, "http://internal.local/api/links", nil)
	reqAPI.Host = "parks.example.com"
	reqAPI.TLS = &tls.ConnectionState{}
	linkRec := httptest.NewRecorder()
	app.ServeHTTP(linkRec, reqAPI)
	if linkRec.Code != http.StatusOK {
		t.Fatalf("/api/links: status=%d body=%s", linkRec.Code, linkRec.Body.String())
	}
	body := linkRec.Body.String()
	if !strings.Contains(body, `"/api/%E8%A1%97/cedar%20ridge/notes/caf%C3%A9%3Fv=1%23top"`) {
		t.Fatalf("Ctx.URL unexpected body: %s", body)
	}
	if !strings.Contains(body, `"https://parks.example.com/api/parks/featured?ref=a+b%26c%3D1"`) {
		t.Fatalf("Ctx.AbsoluteURL unexpected body: %s", body)
	}

	// SignedURL composes cleanly with escaped App.URL output.
	signed, err := forest.TemporarySignedURL(rtURL, "top-secret", time.Minute)
	if err != nil {
		t.Fatalf("TemporarySignedURL: %v", err)
	}
	if err := forest.VerifySignedURL(signed, "top-secret"); err != nil {
		t.Fatalf("VerifySignedURL: %v", err)
	}

	// Error cases.
	if _, err := app.URL("unknown.route", nil); !errors.Is(err, forest.ErrRouteNotFound) {
		t.Fatalf("expected ErrRouteNotFound, got %v", err)
	}
	if _, err := app.URL("trails.note", map[string]string{"trail": "ok"}); !errors.Is(err, forest.ErrMissingRouteParam) {
		t.Fatalf("expected ErrMissingRouteParam, got %v", err)
	}
	if _, err := app.URL("trails.note", map[string]string{"trail": "", "note": "a"}); !errors.Is(err, forest.ErrMissingRouteParam) {
		t.Fatalf("expected ErrMissingRouteParam for empty value, got %v", err)
	}
	if _, err := app.URL("parks.featured", nil, forest.WithURLBase("not-a-url")); !errors.Is(err, forest.ErrInvalidURLBase) {
		t.Fatalf("expected ErrInvalidURLBase, got %v", err)
	}
	if _, err := app.URL("parks.featured", nil, forest.WithURLBase("https://a.com\r\nX-Inject: 1")); !errors.Is(err, forest.ErrInvalidURLBase) {
		t.Fatalf("expected ErrInvalidURLBase on CRLF, got %v", err)
	}
}

func TestNamedRoutesDuplicateAndVersioning(t *testing.T) {
	// Duplicate name in same version fails Init and URL lookup.
	dup := forest.New(nil, forest.WithHealthCheck(false))
	defer dup.Close(t.Context())
	dup.Router().GET("/a", func(c *forest.Ctx) error { return c.NoContent() }).Name("shared")
	dup.Router().GET("/b", func(c *forest.Ctx) error { return c.NoContent() }).Name("shared")
	if _, err := dup.URL("shared", nil); !errors.Is(err, forest.ErrDuplicateRouteName) {
		t.Fatalf("URL before Init: expected ErrDuplicateRouteName, got %v", err)
	}
	if err := dup.Init(t.Context()); !errors.Is(err, forest.ErrDuplicateRouteName) {
		t.Fatalf("Init: expected ErrDuplicateRouteName, got %v", err)
	}

	// Multi-version URI named route disambiguates via WithURLVersion and DefaultVersion.
	app := forest.New(nil,
		forest.WithHealthCheck(false),
		forest.WithGlobalPrefix("/api"),
		forest.WithVersioning(forest.VersioningConfig{
			Type:   forest.VersionURI,
			Prefix: "v",
		}),
	)
	defer app.Close(t.Context())
	app.Router().GET("/orders/{id:uint}", func(c *forest.Ctx) error {
		return c.Text(http.StatusOK, c.Param("id"))
	}).Versions("1", "2").Name("orders.show")
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	if _, err := app.URL("orders.show", map[string]string{"id": "42"}); !errors.Is(err, forest.ErrAmbiguousRouteVersion) {
		t.Fatalf("expected ErrAmbiguousRouteVersion, got %v", err)
	}
	v1, err := app.URL("orders.show", map[string]string{"id": "42"}, forest.WithURLVersion("1"))
	if err != nil || v1 != "/api/v1/orders/42" {
		t.Fatalf("v1 = %q, err=%v", v1, err)
	}
	v2, err := app.URL("orders.show", map[string]string{"id": "42"}, forest.WithURLVersion("2"))
	if err != nil || v2 != "/api/v2/orders/42" {
		t.Fatalf("v2 = %q, err=%v", v2, err)
	}
	if _, err := app.URL("orders.show", map[string]string{"id": "abc"}, forest.WithURLVersion("1")); !errors.Is(err, forest.ErrInvalidRouteParam) {
		t.Fatalf("expected ErrInvalidRouteParam for non-uint, got %v", err)
	}

	// With DefaultVersion set, omitting WithURLVersion picks DefaultVersion.
	appDef := forest.New(nil,
		forest.WithHealthCheck(false),
		forest.WithVersioning(forest.VersioningConfig{
			Type:           forest.VersionURI,
			Prefix:         "v",
			DefaultVersion: "2",
		}),
	)
	defer appDef.Close(t.Context())
	appDef.Router().GET("/orders/{id:uint}", func(c *forest.Ctx) error { return c.NoContent() }).Versions("1", "2").Name("orders.show")
	if err := appDef.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defURL, err := appDef.URL("orders.show", map[string]string{"id": "9"})
	if err != nil || defURL != "/v2/orders/9" {
		t.Fatalf("default version URL = %q, err=%v", defURL, err)
	}
}

/* ───────────────────────── 2. Typed Path Constraints & Patterns ───────────────────────── */

func TestTypedPathConstraintsAndBacktracking(t *testing.T) {
	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(t.Context())
	r := app.Router()

	r.GET("/items/featured", func(c *forest.Ctx) error { return c.Text(200, "static:featured") })
	r.GET("/items/{id:uint}", func(c *forest.Ctx) error { return c.Text(200, "uint:"+c.Param("id")) }).Name("items.uint")
	r.GET("/items/{id:int}", func(c *forest.Ctx) error { return c.Text(200, "int:"+c.Param("id")) }).Name("items.int")
	r.GET("/items/{id:uuid}", func(c *forest.Ctx) error { return c.Text(200, "uuid:"+c.Param("id")) }).Name("items.uuid")
	r.GET("/items/{flag:bool}", func(c *forest.Ctx) error { return c.Text(200, "bool:"+c.Param("flag")) })
	r.GET("/items/{day:date}", func(c *forest.Ctx) error { return c.Text(200, "date:"+c.Param("day")) })
	r.GET("/items/{slug:slug}", func(c *forest.Ctx) error { return c.Text(200, "slug:"+c.Param("slug")) })
	r.GET("/items/:any", func(c *forest.Ctx) error { return c.Text(200, "any:"+c.Param("any")) })

	// Regex with nested braces and colon inside regex.
	r.GET("/archive/{year:[0-9]{4}}/{code:regex:[A-Z]{2,3}}", func(c *forest.Ctx) error {
		return c.Text(200, c.Param("year")+"-"+c.Param("code"))
	}).Name("archive.entry")

	// Backtracking across overlapping constraints (42 matches both uint and slug).
	r.GET("/users/{id:uint}/profile", func(c *forest.Ctx) error { return c.Text(200, "uint-profile:"+c.Param("id")) })
	r.GET("/users/{handle:slug}/about", func(c *forest.Ctx) error { return c.Text(200, "slug-about:"+c.Param("handle")) })

	// Sibling constrained params with different HTTP methods.
	r.POST("/things/{id:uint}", func(c *forest.Ctx) error { return c.Text(201, "post-uint:"+c.Param("id")) })
	r.GET("/things/{slug:slug}", func(c *forest.Ctx) error { return c.Text(200, "get-slug:"+c.Param("slug")) })

	// Built-in float, alpha, alnum, hex, oneof, custom, and group-level Where.
	r.GET("/typed/float/{v:float}", func(c *forest.Ctx) error { return c.Text(200, "float:"+c.Param("v")) })
	r.GET("/typed/alpha/{v:alpha}", func(c *forest.Ctx) error { return c.Text(200, "alpha:"+c.Param("v")) })
	r.GET("/typed/alnum/{v:alnum}", func(c *forest.Ctx) error { return c.Text(200, "alnum:"+c.Param("v")) })
	r.GET("/typed/hex/{v:hex}", func(c *forest.Ctx) error { return c.Text(200, "hex:"+c.Param("v")) })
	r.GET("/typed/fmt/:fmt", func(c *forest.Ctx) error { return c.Text(200, "fmt:"+c.Param("fmt")) }).Where("fmt", forest.ParamOneOf("json", "csv"))

	grp := r.Group("/org/:org").Where("org", forest.ParamSlug())
	grp.GET("/even/:n", func(c *forest.Ctx) error {
		return c.Text(200, c.Param("org")+":"+c.Param("n"))
	}).Where("n", forest.ParamUint()).Where("n", forest.ParamFunc("even", func(v string) bool {
		return len(v) > 0 && (v[len(v)-1]-'0')%2 == 0
	}))

	// Typed handler preserves OpenAPI metadata and clean path without inline constraint syntax.
	type itemReq struct {
		ID uint64 `path:"id"`
	}
	type itemRes struct {
		ID uint64 `json:"id"`
	}
	r.GET("/typed-meta/{id:uint}", forest.HandleNoBody(func(c *forest.Ctx) (itemRes, error) {
		return itemRes{ID: 7}, nil
	})).Summary("Get typed item").Name("typed.meta")
	_ = itemReq{}

	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	cases := []struct {
		method, path string
		status       int
		body         string
		allow        string
	}{
		{"GET", "/items/featured", 200, "static:featured", ""},
		{"GET", "/items/42", 200, "uint:42", ""},
		{"GET", "/items/-7", 200, "int:-7", ""},
		{"GET", "/items/550e8400-e29b-41d4-a716-446655440000", 200, "uuid:550e8400-e29b-41d4-a716-446655440000", ""},
		{"GET", "/items/true", 200, "bool:true", ""},
		{"GET", "/items/2026-12-27", 200, "date:2026-12-27", ""},
		{"GET", "/items/2026-02-30", 200, "slug:2026-02-30", ""}, // invalid calendar date falls through to slug
		{"GET", "/items/cedar-ridge", 200, "slug:cedar-ridge", ""},
		{"GET", "/items/Mixed_Case!", 200, "any:Mixed_Case!", ""},
		{"GET", "/archive/2026/US", 200, "2026-US", ""},
		{"GET", "/archive/26/US", 404, "", ""},
		{"GET", "/archive/2026/us", 404, "", ""},
		{"GET", "/users/42/profile", 200, "uint-profile:42", ""},
		{"GET", "/users/42/about", 200, "slug-about:42", ""},
		{"GET", "/things/42", 200, "get-slug:42", ""},
		{"POST", "/things/42", 201, "post-uint:42", ""},
		{"DELETE", "/things/42", 405, "", "GET, POST"},
		{"GET", "/typed/float/3.14", 200, "float:3.14", ""},
		{"GET", "/typed/float/NaN", 404, "", ""},
		{"GET", "/typed/float/Inf", 404, "", ""},
		{"GET", "/typed/alpha/Forest", 200, "alpha:Forest", ""},
		{"GET", "/typed/alpha/Forest1", 404, "", ""},
		{"GET", "/typed/alnum/Go126", 200, "alnum:Go126", ""},
		{"GET", "/typed/hex/deadBEEF", 200, "hex:deadBEEF", ""},
		{"GET", "/typed/hex/xyz", 404, "", ""},
		{"GET", "/typed/fmt/csv", 200, "fmt:csv", ""},
		{"GET", "/typed/fmt/xml", 404, "", ""},
		{"GET", "/org/pine-co/even/42", 200, "pine-co:42", ""},
		{"GET", "/org/pine-co/even/43", 404, "", ""},
		{"GET", "/org/BAD_ORG/even/42", 404, "", ""},
		{"GET", "/typed-meta/7", 200, "", ""},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.status {
			t.Errorf("%s %s: status=%d, want %d (body=%q)", tc.method, tc.path, rec.Code, tc.status, rec.Body.String())
			continue
		}
		if tc.body != "" && rec.Body.String() != tc.body {
			t.Errorf("%s %s: body=%q, want %q", tc.method, tc.path, rec.Body.String(), tc.body)
		}
		if tc.allow != "" && rec.Header().Get("Allow") != tc.allow {
			t.Errorf("%s %s: Allow=%q, want %q", tc.method, tc.path, rec.Header().Get("Allow"), tc.allow)
		}
	}

	// Verify OpenAPI path is clean ("/typed-meta/{id}") and RouteInfo preserves metadata.
	spec := app.OpenAPISpec()
	paths := spec["paths"].(map[string]map[string]any)
	if _, ok := paths["/typed-meta/{id}"]; !ok {
		t.Fatalf("expected clean OpenAPI path /typed-meta/{id}, got keys: %v", paths)
	}
	if _, bad := paths["/typed-meta/{id:uint}"]; bad {
		t.Fatalf("inline constraint leaked into OpenAPI path")
	}

	var foundMeta bool
	for _, ri := range app.Routes() {
		if ri.Name == "typed.meta" {
			foundMeta = true
			if ri.Path != "/typed-meta/{id}" || ri.Pattern != "/typed-meta/{id:uint}" || ri.Constraints["id"] != "uint" || ri.ResType == nil || ri.Summary != "Get typed item" {
				t.Fatalf("unexpected RouteInfo: %+v", ri)
			}
		}
	}
	if !foundMeta {
		t.Fatal("typed.meta route missing from app.Routes()")
	}

	// URL generation validates constraints.
	if u, err := app.URL("archive.entry", map[string]string{"year": "2026", "code": "USA"}); err != nil || u != "/archive/2026/USA" {
		t.Fatalf("archive.entry URL = %q err=%v", u, err)
	}
	if _, err := app.URL("archive.entry", map[string]string{"year": "26", "code": "USA"}); !errors.Is(err, forest.ErrInvalidRouteParam) {
		t.Fatalf("expected ErrInvalidRouteParam, got %v", err)
	}
}

func TestMethodAndVersionRejectionPrecedenceWithUnrelatedConstraint(t *testing.T) {
	// Case 1: Adding an unrelated constrained route must not alter 405 precedence
	// between param (:id) and wildcard (*path).
	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(t.Context())
	r := app.Router()
	r.POST("/files/:id", func(c *forest.Ctx) error { return c.Text(201, "post:"+c.Param("id")) })
	r.GET("/files/*path", func(c *forest.Ctx) error { return c.Text(200, "wild:"+c.Param("path")) })
	r.GET("/unrelated/{n:int}", func(c *forest.Ctx) error { return c.Text(200, "n:"+c.Param("n")) })
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/files/x", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST" {
		t.Fatalf("GET /files/x: got %d Allow=%q body=%q, want 405 Allow=POST", rec.Code, rec.Header().Get("Allow"), rec.Body.String())
	}
	// Deeper path still reaches wildcard.
	recDeep := httptest.NewRecorder()
	app.ServeHTTP(recDeep, httptest.NewRequest(http.MethodGet, "/files/a/b", nil))
	if recDeep.Code != http.StatusOK || recDeep.Body.String() != "wild:a/b" {
		t.Fatalf("GET /files/a/b: got %d %q, want 200 wild:a/b", recDeep.Code, recDeep.Body.String())
	}

	// Case 2: Static /users/me (v2) vs /users/:id (v1) with unrelated constraint.
	// GET /users/me at v1 must reject (405) just like unconstrained Forest and NOT fall through to :id.
	vApp := forest.New(nil,
		forest.WithHealthCheck(false),
		forest.WithVersioning(forest.VersioningConfig{
			Type:   forest.VersionHeader,
			Header: "X-API-Version",
		}),
	)
	defer vApp.Close(t.Context())
	vr := vApp.Router()
	vr.GET("/users/me", func(c *forest.Ctx) error { return c.Text(200, "me-v2") }).Version("2")
	vr.GET("/users/:id", func(c *forest.Ctx) error { return c.Text(200, "id-v1:"+c.Param("id")) }).Version("1")
	vr.GET("/unrelated/{n:int}", func(c *forest.Ctx) error { return c.Text(200, "n:"+c.Param("n")) }).Version(forest.VersionNeutral)
	if err := vApp.Init(t.Context()); err != nil {
		t.Fatalf("vApp Init: %v", err)
	}

	reqV1Me := httptest.NewRequest(http.MethodGet, "/users/me", nil)
	reqV1Me.Header.Set("X-API-Version", "1")
	recV1Me := httptest.NewRecorder()
	vApp.ServeHTTP(recV1Me, reqV1Me)
	if recV1Me.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /users/me at v1: got %d %q, want 405 (must not fall through to /users/:id)", recV1Me.Code, recV1Me.Body.String())
	}

	reqV2Me := httptest.NewRequest(http.MethodGet, "/users/me", nil)
	reqV2Me.Header.Set("X-API-Version", "2")
	recV2Me := httptest.NewRecorder()
	vApp.ServeHTTP(recV2Me, reqV2Me)
	if recV2Me.Code != http.StatusOK || recV2Me.Body.String() != "me-v2" {
		t.Fatalf("GET /users/me at v2: got %d %q, want 200 me-v2", recV2Me.Code, recV2Me.Body.String())
	}

	reqV1Other := httptest.NewRequest(http.MethodGet, "/users/alice", nil)
	reqV1Other.Header.Set("X-API-Version", "1")
	recV1Other := httptest.NewRecorder()
	vApp.ServeHTTP(recV1Other, reqV1Other)
	if recV1Other.Code != http.StatusOK || recV1Other.Body.String() != "id-v1:alice" {
		t.Fatalf("GET /users/alice at v1: got %d %q, want 200 id-v1:alice", recV1Other.Code, recV1Other.Body.String())
	}
}

func TestRouteWhereRejectsMissingOrWildcardParam(t *testing.T) {
	assertPanics := func(t *testing.T, name string, fn func()) {
		t.Helper()
		defer func() {
			if r := recover(); r == nil {
				t.Errorf("%s: expected panic, but succeeded silently", name)
			}
		}()
		fn()
	}

	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(t.Context())
	r := app.Router()
	noop := func(c *forest.Ctx) error { return c.NoContent() }

	assertPanics(t, "nonexistent param on Where", func() {
		r.GET("/users/:id", noop).Where("user_id", forest.ParamUint())
	})
	assertPanics(t, "nonexistent param on WhereRegex", func() {
		r.GET("/users", noop).WhereRegex("id", "[0-9]+")
	})
	assertPanics(t, "named wildcard param on Where", func() {
		r.GET("/files/*path", noop).Where("path", forest.ParamSlug())
	})
	assertPanics(t, "anonymous wildcard param on Where", func() {
		r.GET("/files/*", noop).Where("filepath", forest.ParamSlug())
	})
	assertPanics(t, "missing param on fallback Where", func() {
		r.Group("/api").Fallback(noop).Where("missing", forest.ParamUint())
	})
}

/* ───────────────────────── 3. Match Predicates (Host, Media Type, Combinators) ───────────────────────── */

func TestMatchPredicatesHostMediaTypeAndCombinators(t *testing.T) {
	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(t.Context())
	r := app.Router()

	// Host routing (exact, port-specific, wildcard subdomain, IPv6).
	apiHost := r.Group("/status").Host("api.example.com")
	apiHost.GET("", func(c *forest.Ctx) error { return c.Text(200, "api-host") })

	portHost := r.Group("/status").Host("api.example.com:9443")
	portHost.GET("", func(c *forest.Ctx) error { return c.Text(200, "api-port-9443") })

	subHost := r.Group("/status").Host("*.tenants.example.com")
	subHost.GET("", func(c *forest.Ctx) error { return c.Text(200, "tenant-sub") })

	ipv6Host := r.Group("/status").Host("[::1]")
	ipv6Host.GET("", func(c *forest.Ctx) error { return c.Text(200, "ipv6") })

	// Host predicate backtracking: static route restricted to admin host must not shadow :id on public host.
	r.GET("/pages/secret", func(c *forest.Ctx) error { return c.Text(200, "admin-secret") }).Host("admin.example.com")
	r.GET("/pages/:slug", func(c *forest.Ctx) error { return c.Text(200, "public-page:"+c.Param("slug")) }).Host("public.example.com")

	// Content-Type routing.
	r.POST("/events", func(c *forest.Ctx) error { return c.Text(201, "json-event") }).ContentType("application/json")
	r.POST("/events", func(c *forest.Ctx) error { return c.Text(201, "v2-json") }).ContentType("application/json; profile=v2")
	r.POST("/events", func(c *forest.Ctx) error { return c.Text(201, "text-event") }).ContentType("text/*")

	// Accept negotiation (registered JSON first, HTML second — browser Accept must still prefer HTML!).
	r.GET("/report", func(c *forest.Ctx) error { return c.Text(200, "report-json") }).Accept("application/json")
	r.GET("/report", func(c *forest.Ctx) error { return c.Text(200, "report-html") }).Accept("text/html")
	r.GET("/report", func(c *forest.Ctx) error { return c.Text(200, "report-default") })

	// Combinators: Header, Query, Scheme, All/Any/Not.
	r.GET("/feature", func(c *forest.Ctx) error { return c.Text(200, "beta-https") }).Match(
		forest.MatchAll(
			forest.MatchScheme("https"),
			forest.MatchAny(
				forest.MatchHeader("X-Beta", "1"),
				forest.MatchQuery("beta", "true"),
			),
			forest.MatchNot(forest.MatchQueryExists("disable")),
		),
	)
	r.GET("/feature", func(c *forest.Ctx) error { return c.Text(200, "stable") })

	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	do := func(method, target, host string, headers map[string][]string, tlsOn bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		if host != "" {
			req.Host = host
		}
		for k, vals := range headers {
			for _, v := range vals {
				req.Header.Add(k, v)
			}
		}
		if tlsOn {
			req.TLS = &tls.ConnectionState{}
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}

	// Host checks.
	if rec := do("GET", "/status", "API.EXAMPLE.COM:8080", nil, false); rec.Code != 200 || rec.Body.String() != "api-host" {
		t.Errorf("api host with port: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("GET", "/status", "api.example.com:9443", nil, false); rec.Code != 200 || rec.Body.String() != "api-port-9443" {
		t.Errorf("exact host+port should beat host without port: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("GET", "/status", "acme.tenants.example.com", nil, false); rec.Code != 200 || rec.Body.String() != "tenant-sub" {
		t.Errorf("wildcard subdomain: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("GET", "/status", "tenants.example.com", nil, false); rec.Code != 404 {
		t.Errorf("apex must not match wildcard *.tenants.example.com: got %d", rec.Code)
	}
	if rec := do("GET", "/status", "evil-tenants.example.com", nil, false); rec.Code != 404 {
		t.Errorf("suffix spoofing must not match wildcard: got %d", rec.Code)
	}
	if rec := do("GET", "/status", "[::1]:8080", nil, false); rec.Code != 200 || rec.Body.String() != "ipv6" {
		t.Errorf("ipv6 host: %d %q", rec.Code, rec.Body.String())
	}

	// 405 isolation across hosts: DELETE /status on unknown host is 404, on api.example.com is 405.
	if rec := do("DELETE", "/status", "unknown.example.com", nil, false); rec.Code != 404 {
		t.Errorf("DELETE on unmatched host should be 404, got %d", rec.Code)
	}
	if rec := do("DELETE", "/status", "api.example.com", nil, false); rec.Code != 405 || rec.Header().Get("Allow") != "GET" {
		t.Errorf("DELETE on matched host should be 405 Allow:GET, got %d %q", rec.Code, rec.Header().Get("Allow"))
	}

	// Backtracking when static node's host predicate fails.
	if rec := do("GET", "/pages/secret", "admin.example.com", nil, false); rec.Code != 200 || rec.Body.String() != "admin-secret" {
		t.Errorf("admin secret: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("GET", "/pages/secret", "public.example.com", nil, false); rec.Code != 200 || rec.Body.String() != "public-page:secret" {
		t.Errorf("public backtrack: %d %q", rec.Code, rec.Body.String())
	}

	// Content-Type checks (exact + params beats exact beats type/*).
	if rec := do("POST", "/events", "example.com", map[string][]string{"Content-Type": {"application/json; charset=utf-8"}}, false); rec.Code != 201 || rec.Body.String() != "json-event" {
		t.Errorf("json content-type: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("POST", "/events", "example.com", map[string][]string{"Content-Type": {"application/json; charset=utf-8; profile=v2"}}, false); rec.Code != 201 || rec.Body.String() != "v2-json" {
		t.Errorf("parameterized content-type should beat plain application/json: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("POST", "/events", "example.com", map[string][]string{"Content-Type": {"text/csv; charset=utf-8"}}, false); rec.Code != 201 || rec.Body.String() != "text-event" {
		t.Errorf("text/* content-type: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("POST", "/events", "example.com", map[string][]string{"Content-Type": {"application/octet-stream"}}, false); rec.Code != 404 {
		t.Errorf("unmatched content-type should be 404, got %d", rec.Code)
	}

	// Accept checks (q-values, specificity, q=0 exclusion, missing Accept, multi-header).
	if rec := do("GET", "/report", "example.com", map[string][]string{"Accept": {"text/html, application/xhtml+xml, */*;q=0.8"}}, false); rec.Code != 200 || rec.Body.String() != "report-html" {
		t.Errorf("browser Accept should prefer HTML over JSON: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("GET", "/report", "example.com", map[string][]string{"Accept": {"application/json"}}, false); rec.Code != 200 || rec.Body.String() != "report-json" {
		t.Errorf("JSON Accept: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("GET", "/report", "example.com", map[string][]string{"Accept": {"application/json;q=0, */*;q=0.5"}}, false); rec.Code != 200 || rec.Body.String() != "report-html" {
		t.Errorf("q=0 must exclude JSON and pick HTML via */*: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("GET", "/report", "example.com", nil, false); rec.Code != 200 || rec.Body.String() != "report-default" {
		t.Errorf("missing Accept should hit unpredicated default: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("GET", "/report", "example.com", map[string][]string{"Accept": {"text/plain", "application/json;q=0.7"}}, false); rec.Code != 200 || rec.Body.String() != "report-json" {
		t.Errorf("multi-header Accept: %d %q", rec.Code, rec.Body.String())
	}

	// Combinator checks.
	if rec := do("GET", "/feature?beta=true", "example.com", nil, true); rec.Code != 200 || rec.Body.String() != "beta-https" {
		t.Errorf("https+query beta: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("GET", "/feature?beta=true&disable=1", "example.com", nil, true); rec.Code != 200 || rec.Body.String() != "stable" {
		t.Errorf("MatchNot disable: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("GET", "/feature", "example.com", map[string][]string{"X-Beta": {"1"}}, false); rec.Code != 200 || rec.Body.String() != "stable" {
		t.Errorf("http should not match https predicate: %d %q", rec.Code, rec.Body.String())
	}
	// Unverified URL.Scheme="https" without active r.TLS must NOT match MatchScheme("https").
	spoofReq := httptest.NewRequest("GET", "https://example.com/feature?beta=true", nil)
	spoofReq.TLS = nil
	spoofRec := httptest.NewRecorder()
	app.ServeHTTP(spoofRec, spoofReq)
	if spoofRec.Code != 200 || spoofRec.Body.String() != "stable" {
		t.Errorf("unverified URL.Scheme=https without TLS must not match MatchScheme(https): %d %q", spoofRec.Code, spoofRec.Body.String())
	}

	// ServeBuffered (fast engine) parity with Host + Accept predicates.
	bw := &bufferedRec{header: make(http.Header)}
	app.ServeBuffered(bw, &forest.BufferedRequest{
		Method:  "GET",
		Target:  "/report",
		Host:    "example.com",
		Header:  "Accept: text/html, */*;q=0.5\r\n",
		Context: t.Context(),
	})
	if bw.status != 200 || string(bw.body) != "report-html" {
		t.Errorf("ServeBuffered Accept: status=%d body=%q", bw.status, string(bw.body))
	}
}

func TestExactPortHostPredicate(t *testing.T) {
	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(t.Context())
	app.Router().GET("/p", func(c *forest.Ctx) error { return c.Text(200, "port-8443") }).Host("api.example.com:8443")
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	for _, tc := range []struct {
		host   string
		status int
	}{
		{"api.example.com:8443", 200},
		{"API.EXAMPLE.COM:8443", 200},
		{"api.example.com:8080", 404},
		{"api.example.com", 404},
	} {
		req := httptest.NewRequest("GET", "/p", nil)
		req.Host = tc.host
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Errorf("host %q: got %d, want %d", tc.host, rec.Code, tc.status)
		}
	}
}

/* ───────────────────────── 4. Group-Specific Fallbacks & Auth Guard Isolation ───────────────────────── */

func TestGroupFallbacksAndAuthorizationSeparation(t *testing.T) {
	app := forest.New(nil, forest.WithHealthCheck(false))
	defer app.Close(t.Context())
	r := app.Router()

	// Root fallback.
	r.Fallback(func(c *forest.Ctx) error {
		return c.Text(http.StatusNotFound, "root-fallback:"+c.Path())
	})

	// /api group with middleware + JSON fallback.
	api := r.Group("/api")
	api.Use(func(next forest.HandlerFunc) forest.HandlerFunc {
		return func(c *forest.Ctx) error {
			c.SetHeader("X-Group", "api")
			return next(c)
		}
	})
	api.GET("/items", func(c *forest.Ctx) error { return c.OK(map[string]string{"ok": "items"}) })
	api.Fallback(func(c *forest.Ctx) error {
		return c.JSON(http.StatusNotFound, map[string]string{"fallback": "api", "path": c.Path()})
	})

	// Nested /api/v2 group with its own more-specific fallback.
	v2 := api.Group("/v2")
	v2.Fallback(func(c *forest.Ctx) error {
		return c.JSON(http.StatusNotFound, map[string]string{"fallback": "api-v2", "path": c.Path()})
	})

	// Parameterized + constrained group fallback captures params on Ctx and http.Request.
	tenants := r.Group("/tenants/{tenant:slug}")
	tenants.Fallback(func(c *forest.Ctx) error {
		return c.Text(http.StatusNotFound, "tenant-fallback:"+c.Param("tenant")+":"+c.Request().PathValue("tenant"))
	})

	// SECURITY BOUNDARY TEST:
	// Admin group has BOTH Host predicate AND authorization Guard.
	// A denied Guard MUST NEVER fall through to any less-protected route or fallback!
	requireAdmin := forest.GuardFunc(func(c *forest.Ctx) (bool, error) {
		if c.Header("Authorization") != "Bearer admin-token" {
			return false, forest.Forbidden("admin required")
		}
		return true, nil
	})
	admin := r.Group("/admin").Host("admin.example.com").Guards(requireAdmin)
	admin.GET("/secret/{id:uint}", func(c *forest.Ctx) error {
		return c.Text(200, "secret:"+c.Param("id"))
	})
	admin.Fallback(func(c *forest.Ctx) error {
		return c.Text(http.StatusNotFound, "admin-fallback")
	})

	// Guarded + Host-predicated group with its own fallback (no unpredicated wildcard under /ops).
	ops := r.Group("/ops").Host("admin.example.com").Guards(requireAdmin)
	ops.GET("/ping", func(c *forest.Ctx) error { return c.Text(200, "ops-pong") })
	ops.Fallback(func(c *forest.Ctx) error {
		return c.Text(http.StatusNotFound, "ops-fallback")
	})

	// Less-protected catch-all route under /admin on ALL hosts!
	// When Host is admin.example.com, /admin/secret/42 MUST select the guarded route
	// and return 403 when unauthenticated — NEVER fall through to this wildcard!
	r.GET("/admin/*rest", func(c *forest.Ctx) error {
		return c.Text(200, "public-catchall:"+c.Param("rest"))
	})

	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	do := func(method, path, host, auth string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if host != "" {
			req.Host = host
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		return rec
	}

	// 1. Root fallback.
	if rec := do("GET", "/unknown", "example.com", ""); rec.Code != 404 || rec.Body.String() != "root-fallback:/unknown" {
		t.Errorf("root fallback: %d %q", rec.Code, rec.Body.String())
	}

	// 2. /api fallback inherits /api middleware; /api-other does NOT match /api!
	if rec := do("GET", "/api/missing", "example.com", ""); rec.Code != 404 || rec.Header().Get("X-Group") != "api" || !strings.Contains(rec.Body.String(), `"fallback":"api"`) {
		t.Errorf("api fallback: %d hdr=%q body=%q", rec.Code, rec.Header().Get("X-Group"), rec.Body.String())
	}
	if rec := do("GET", "/api-other/missing", "example.com", ""); rec.Code != 404 || rec.Body.String() != "root-fallback:/api-other/missing" {
		t.Errorf("segment boundary check failed: %d %q", rec.Code, rec.Body.String())
	}

	// 3. Nested /api/v2 fallback wins over /api and still runs /api middleware.
	if rec := do("GET", "/api/v2/missing", "example.com", ""); rec.Code != 404 || rec.Header().Get("X-Group") != "api" || !strings.Contains(rec.Body.String(), `"fallback":"api-v2"`) {
		t.Errorf("api/v2 fallback: %d hdr=%q body=%q", rec.Code, rec.Header().Get("X-Group"), rec.Body.String())
	}

	// 4. Existing 405 Method Not Allowed is preserved and does NOT hit fallback.
	if rec := do("DELETE", "/api/items", "example.com", ""); rec.Code != 405 || rec.Header().Get("Allow") != "GET" {
		t.Errorf("expected 405 Allow:GET on /api/items, got %d %q", rec.Code, rec.Header().Get("Allow"))
	}

	// 5. Parameterized + constrained group fallback.
	if rec := do("GET", "/tenants/cedar-ridge/nope", "example.com", ""); rec.Code != 404 || rec.Body.String() != "tenant-fallback:cedar-ridge:cedar-ridge" {
		t.Errorf("tenant fallback: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("GET", "/tenants/INVALID/nope", "example.com", ""); rec.Code != 404 || rec.Body.String() != "root-fallback:/tenants/INVALID/nope" {
		t.Errorf("invalid tenant slug should hit root fallback: %d %q", rec.Code, rec.Body.String())
	}

	// 6. CRITICAL SECURITY INVARIANT: denied authorization Guard NEVER falls through!
	if rec := do("GET", "/admin/secret/42", "admin.example.com", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: unauthenticated /admin/secret/42 got %d %q, MUST be 403 and NEVER fall through!", rec.Code, rec.Body.String())
	}
	if rec := do("GET", "/admin/secret/42", "admin.example.com", "Bearer admin-token"); rec.Code != 200 || rec.Body.String() != "secret:42" {
		t.Errorf("authenticated /admin/secret/42: %d %q", rec.Code, rec.Body.String())
	}
	// Wrong host DOES select the public catch-all because Host is a match predicate, not auth.
	if rec := do("GET", "/admin/secret/42", "public.example.com", ""); rec.Code != 200 || rec.Body.String() != "public-catchall:secret/42" {
		t.Errorf("wrong host should not match admin.example.com route: %d %q", rec.Code, rec.Body.String())
	}
	// Ops group fallback inherits Host predicate AND requireAdmin guard.
	if rec := do("GET", "/ops/missing", "admin.example.com", ""); rec.Code != http.StatusForbidden {
		t.Errorf("ops fallback without auth should be 403, got %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("GET", "/ops/missing", "admin.example.com", "Bearer admin-token"); rec.Code != 404 || rec.Body.String() != "ops-fallback" {
		t.Errorf("ops fallback with auth: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("GET", "/ops/missing", "public.example.com", ""); rec.Code != 404 || rec.Body.String() != "root-fallback:/ops/missing" {
		t.Errorf("ops fallback on non-admin host should fall back to root: %d %q", rec.Code, rec.Body.String())
	}

	// Fallbacks must NOT pollute app.Routes() or OpenAPI.
	for _, ri := range app.Routes() {
		if ri.Method == "" {
			t.Fatalf("fallback leaked into app.Routes(): %+v", ri)
		}
	}
}

func TestVersionedGroupFallbacksAndConcurrentDispatch(t *testing.T) {
	app := forest.New(nil,
		forest.WithHealthCheck(false),
		forest.WithGlobalPrefix("/api"),
		forest.WithVersioning(forest.VersioningConfig{
			Type:   forest.VersionURI,
			Prefix: "v",
		}),
	)
	defer app.Close(t.Context())

	v1 := app.Router().Group("/items").Version("1")
	v1.GET("/{id:uint}", func(c *forest.Ctx) error { return c.Text(200, "v1:"+c.Param("id")) }).Name("items.show")
	v1.Fallback(func(c *forest.Ctx) error { return c.Text(404, "v1-fallback") })

	v2 := app.Router().Group("/items").Version("2")
	v2.GET("/{id:uuid}", func(c *forest.Ctx) error { return c.Text(200, "v2:"+c.Param("id")) }).Name("items.show")
	v2.Fallback(func(c *forest.Ctx) error { return c.Text(404, "v2-fallback") })

	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// Concurrent requests + concurrent URL generation under -race.
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			for range 20 {
				rec := httptest.NewRecorder()
				if i%2 == 0 {
					app.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/items/bad", nil))
					if rec.Code != 404 || rec.Body.String() != "v1-fallback" {
						t.Errorf("v1 fallback: %d %q", rec.Code, rec.Body.String())
					}
					u, err := app.URL("items.show", map[string]string{"id": "42"}, forest.WithURLVersion("1"))
					if err != nil || u != "/api/v1/items/42" {
						t.Errorf("v1 URL: %q %v", u, err)
					}
				} else {
					app.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v2/items/bad", nil))
					if rec.Code != 404 || rec.Body.String() != "v2-fallback" {
						t.Errorf("v2 fallback: %d %q", rec.Code, rec.Body.String())
					}
					u, err := app.URL("items.show", map[string]string{"id": "550e8400-e29b-41d4-a716-446655440000"}, forest.WithURLVersion("2"))
					if err != nil || u != "/api/v2/items/550e8400-e29b-41d4-a716-446655440000" {
						t.Errorf("v2 URL: %q %v", u, err)
					}
				}
			}
		})
	}
	wg.Wait()
}

type routingBenchResponse struct {
	header http.Header
	status int
	size   int
}

func (w *routingBenchResponse) Header() http.Header         { return w.header }
func (w *routingBenchResponse) WriteHeader(code int)        { w.status = code }
func (w *routingBenchResponse) Write(b []byte) (int, error) { w.size += len(b); return len(b), nil }

type bufferedRec struct {
	header http.Header
	status int
	body   []byte
}

func (w *bufferedRec) Header() http.Header         { return w.header }
func (w *bufferedRec) WriteHeader(code int)        { w.status = code }
func (w *bufferedRec) Write(b []byte) (int, error) { w.body = append(w.body, b...); return len(b), nil }
func (*bufferedRec) ForestBufferedResponse()       {}
func (w *bufferedRec) ForestHeader(k, v string, add bool) bool {
	if add {
		w.header.Add(k, v)
	} else {
		w.header.Set(k, v)
	}
	return true
}
func (w *bufferedRec) ForestWrite(status int, ct string, body []byte) (bool, error) {
	w.status = status
	w.header.Set("Content-Type", ct)
	w.body = append(w.body[:0], body...)
	return true, nil
}

/* ───────────────────────── 5. Benchmarks: Ordinary vs Constrained / Predicated ───────────────────────── */

func BenchmarkRoutingOrdinaryVsAdvanced(b *testing.B) {
	// 1. Ordinary unconstrained app (fast path untouched).
	ordinary := forest.New(nil, forest.WithHealthCheck(false))
	defer ordinary.Close(b.Context())
	ordinary.Router().GET("/items/:id", func(c *forest.Ctx) error {
		return c.Text(200, c.Param("id"))
	})
	if err := ordinary.Init(b.Context()); err != nil {
		b.Fatal(err)
	}

	// 2. Advanced app with constrained params, host/accept predicates, and group fallback.
	advanced := forest.New(nil, forest.WithHealthCheck(false))
	defer advanced.Close(b.Context())
	ar := advanced.Router()
	ar.GET("/plain/static", func(c *forest.Ctx) error {
		return c.Text(200, "ok")
	})
	ar.GET("/items/{id:uint}", func(c *forest.Ctx) error {
		return c.Text(200, c.Param("id"))
	}).Name("items.show")
	ar.GET("/reports", func(c *forest.Ctx) error {
		return c.Text(200, "json")
	}).Host("api.example.com").Accept("application/json")
	ar.Group("/api").Fallback(func(c *forest.Ctx) error {
		return c.Text(404, "missing")
	})
	if err := advanced.Init(b.Context()); err != nil {
		b.Fatal(err)
	}

	runBench := func(b *testing.B, app *forest.App, path, host, accept string, wantStatus int) {
		base := httptest.NewRequest(http.MethodGet, path, nil)
		if host != "" {
			base.Host = host
		}
		if accept != "" {
			base.Header.Set("Accept", accept)
		}
		req := new(http.Request)
		w := &routingBenchResponse{header: make(http.Header)}
		b.ReportAllocs()
		for b.Loop() {
			*req = *base
			clear(w.header)
			w.status, w.size = 0, 0
			app.ServeHTTP(w, req)
			if w.status != wantStatus {
				b.Fatalf("status=%d, want %d", w.status, wantStatus)
			}
		}
	}

	b.Run("OrdinaryParam", func(b *testing.B) {
		runBench(b, ordinary, "/items/42", "example.com", "", 200)
	})
	b.Run("AdvancedStaticFastChain", func(b *testing.B) {
		runBench(b, advanced, "/plain/static", "example.com", "", 200)
	})
	b.Run("ConstrainedUintParam", func(b *testing.B) {
		runBench(b, advanced, "/items/42", "example.com", "", 200)
	})
	b.Run("HostAndAcceptPredicate", func(b *testing.B) {
		runBench(b, advanced, "/reports", "api.example.com", "application/json", 200)
	})
	b.Run("GroupFallback", func(b *testing.B) {
		runBench(b, advanced, "/api/missing", "example.com", "", 404)
	})
	b.Run("ReverseURLGeneration", func(b *testing.B) {
		params := map[string]string{"id": "42"}
		b.ReportAllocs()
		for b.Loop() {
			u, err := advanced.URL("items.show", params)
			if err != nil || u != "/items/42" {
				b.Fatalf("URL=%q err=%v", u, err)
			}
		}
	})
	_ = fmt.Sprint
}
