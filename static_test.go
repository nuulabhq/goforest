package forest_test

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nuulabhq/goforest"
)

func TestStaticSafeDefaults(t *testing.T) {
	modTime := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	fsys := fstest.MapFS{
		"index.html":            {Data: []byte("<h1>Root</h1>"), ModTime: modTime},
		"docs/index.html":       {Data: []byte("<h1>Docs</h1>"), ModTime: modTime},
		"noindex/readme.txt":    {Data: []byte("plain text"), ModTime: modTime},
		"assets/app.js":         {Data: []byte("console.log('ok');"), ModTime: modTime},
		".env":                  {Data: []byte("SECRET=1"), ModTime: modTime},
		".git/config":           {Data: []byte("[core]"), ModTime: modTime},
		"sub/.secret":           {Data: []byte("hidden"), ModTime: modTime},
		".well-known/hello.txt": {Data: []byte("well-known"), ModTime: modTime},
	}

	app := forest.New(nil)
	forest.MountStatic(app.Router(), "/static", fsys)
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// Normal file works with ETag and Accept-Ranges.
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/static/assets/app.js", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "console.log('ok')") {
		t.Fatalf("expected 200 for app.js, got %d %q", rec.Code, rec.Body.String())
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("expected automatic ETag header")
	}
	if rec.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("expected Accept-Ranges: bytes, got %q", rec.Header().Get("Accept-Ranges"))
	}

	// Conditional request with If-None-Match returns 304 Not Modified.
	condReq := httptest.NewRequest(http.MethodGet, "/static/assets/app.js", nil)
	condReq.Header.Set("If-None-Match", etag)
	condRec := httptest.NewRecorder()
	app.ServeHTTP(condRec, condReq)
	if condRec.Code != http.StatusNotModified || condRec.Body.Len() != 0 {
		t.Fatalf("expected 304 empty body, got %d len=%d", condRec.Code, condRec.Body.Len())
	}

	// Directory with index redirects /static/docs -> /static/docs/ and serves index.html.
	redirRec := httptest.NewRecorder()
	app.ServeHTTP(redirRec, httptest.NewRequest(http.MethodGet, "/static/docs", nil))
	if redirRec.Code != http.StatusMovedPermanently || redirRec.Header().Get("Location") != "/static/docs/" {
		t.Fatalf("expected 301 to /static/docs/, got %d loc=%q", redirRec.Code, redirRec.Header().Get("Location"))
	}
	idxRec := httptest.NewRecorder()
	app.ServeHTTP(idxRec, httptest.NewRequest(http.MethodGet, "/static/docs/", nil))
	if idxRec.Code != http.StatusOK || idxRec.Body.String() != "<h1>Docs</h1>" {
		t.Fatalf("expected docs index, got %d %q", idxRec.Code, idxRec.Body.String())
	}

	// Missing index does NOT leak directory listing by default.
	missingIdxRec := httptest.NewRecorder()
	app.ServeHTTP(missingIdxRec, httptest.NewRequest(http.MethodGet, "/static/noindex/", nil))
	if missingIdxRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for directory without index, got %d %q", missingIdxRec.Code, missingIdxRec.Body.String())
	}
	if strings.Contains(missingIdxRec.Body.String(), "readme.txt") {
		t.Fatalf("directory listing leaked file name: %q", missingIdxRec.Body.String())
	}

	// Hidden files denied with 404 by default.
	for _, hidden := range []string{"/static/.env", "/static/.git/config", "/static/sub/.secret", "/static/.well-known/hello.txt"} {
		hRec := httptest.NewRecorder()
		app.ServeHTTP(hRec, httptest.NewRequest(http.MethodGet, hidden, nil))
		if hRec.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for hidden path %q, got %d", hidden, hRec.Code)
		}
	}

	// Path traversal rejected.
	travReq := httptest.NewRequest(http.MethodGet, "/static/assets/../../.env", nil)
	travReq.URL.Path = "/static/assets/../../.env"
	travRec := httptest.NewRecorder()
	app.ServeHTTP(travRec, travReq)
	if travRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for traversal, got %d", travRec.Code)
	}
}

func TestStaticDirectoryListingHiddenPoliciesAndCustomIndex(t *testing.T) {
	fsys := fstest.MapFS{
		"dir/default.htm":          {Data: []byte("custom index")},
		"browse/file a.txt":        {Data: []byte("hello")},
		"browse/sub/nested.txt":    {Data: []byte("nested")},
		"browse/.hidden":           {Data: []byte("secret")},
		".well-known/security.txt": {Data: []byte("Contact: security@example.com")},
		".env":                     {Data: []byte("TOKEN=abc")},
	}

	app := forest.New(nil)
	forest.MountStatic(app.Router(), "/pub", fsys, forest.StaticConfig{
		DirectoryListing:      true,
		HiddenFiles:           forest.HiddenFilesForbidden,
		AllowedHiddenPrefixes: []string{".well-known"},
		IndexFiles:            []string{"default.htm", "index.html"},
	})
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// Custom index file served.
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/pub/dir/", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "custom index" {
		t.Fatalf("expected custom index, got %d %q", rec.Code, rec.Body.String())
	}

	// Directory listing enabled and omits hidden entries.
	listRec := httptest.NewRecorder()
	app.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/pub/browse/", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("expected 200 listing, got %d", listRec.Code)
	}
	body := listRec.Body.String()
	if !strings.Contains(body, "file%20a.txt") || !strings.Contains(body, "sub/") {
		t.Fatalf("listing missing expected entries: %s", body)
	}
	if strings.Contains(body, ".hidden") {
		t.Fatalf("listing leaked hidden entry: %s", body)
	}

	// HEAD on directory listing sets Content-Length with empty body.
	headRec := httptest.NewRecorder()
	app.ServeHTTP(headRec, httptest.NewRequest(http.MethodHead, "/pub/browse/", nil))
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 || headRec.Header().Get("Content-Length") == "" {
		t.Fatalf("unexpected HEAD listing: code=%d len=%d cl=%q", headRec.Code, headRec.Body.Len(), headRec.Header().Get("Content-Length"))
	}

	// AllowedHiddenPrefixes permits .well-known while denying .env with 403.
	wkRec := httptest.NewRecorder()
	app.ServeHTTP(wkRec, httptest.NewRequest(http.MethodGet, "/pub/.well-known/security.txt", nil))
	if wkRec.Code != http.StatusOK || !strings.Contains(wkRec.Body.String(), "security@example.com") {
		t.Fatalf("expected 200 for .well-known, got %d", wkRec.Code)
	}
	envRec := httptest.NewRecorder()
	app.ServeHTTP(envRec, httptest.NewRequest(http.MethodGet, "/pub/.env", nil))
	if envRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for .env under HiddenFilesForbidden, got %d", envRec.Code)
	}
}

func TestStaticRangesETagAndCachePolicies(t *testing.T) {
	payload := "0123456789abcdefghijklmnopqrstuvwxyz"
	// Zero ModTime tests content-hash ETag fallback (as on embed.FS).
	fsys := fstest.MapFS{
		"index.html":           {Data: []byte("<html>spa</html>")},
		"assets/app.a1b2c3.js": {Data: []byte(payload)},
		"assets/plain.txt":     {Data: []byte(payload)},
	}

	app := forest.New(nil)
	forest.MountStatic(app.Router(), "/ranged", fsys, forest.StaticConfig{
		StrongETag:        true,
		CacheControl:      "public, max-age=300",
		IndexCacheControl: "no-cache",
		CachePolicy: func(relPath string, _ fs.FileInfo) string {
			if strings.Contains(relPath, ".a1b2c3.") {
				return "public, max-age=31536000, immutable"
			}
			return ""
		},
	})
	forest.MountStatic(app.Router(), "/noranges", fsys, forest.StaticConfig{
		DisableRanges: true,
		DisableETag:   true,
	})
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// Strong ETag + immutable CachePolicy on hashed asset.
	assetRec := httptest.NewRecorder()
	app.ServeHTTP(assetRec, httptest.NewRequest(http.MethodGet, "/ranged/assets/app.a1b2c3.js", nil))
	if assetRec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", assetRec.Code)
	}
	etag := assetRec.Header().Get("ETag")
	if !strings.HasPrefix(etag, `"`) || strings.HasPrefix(etag, `W/`) {
		t.Fatalf("expected strong ETag, got %q", etag)
	}
	if got := assetRec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("unexpected Cache-Control: %q", got)
	}

	// IndexCacheControl overrides default CacheControl for index.html.
	idxRec := httptest.NewRecorder()
	app.ServeHTTP(idxRec, httptest.NewRequest(http.MethodGet, "/ranged/", nil))
	if got := idxRec.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("expected no-cache for index.html, got %q", got)
	}

	// Byte range 206 Partial Content.
	rangeReq := httptest.NewRequest(http.MethodGet, "/ranged/assets/plain.txt", nil)
	rangeReq.Header.Set("Range", "bytes=0-9")
	rangeRec := httptest.NewRecorder()
	app.ServeHTTP(rangeRec, rangeReq)
	if rangeRec.Code != http.StatusPartialContent || rangeRec.Body.String() != "0123456789" {
		t.Fatalf("expected 206 '0123456789', got %d %q", rangeRec.Code, rangeRec.Body.String())
	}
	if !strings.HasPrefix(rangeRec.Header().Get("Content-Range"), "bytes 0-9/") {
		t.Fatalf("unexpected Content-Range: %q", rangeRec.Header().Get("Content-Range"))
	}

	// Unsatisfiable range returns 416.
	badRangeReq := httptest.NewRequest(http.MethodGet, "/ranged/assets/plain.txt", nil)
	badRangeReq.Header.Set("Range", "bytes=999-1000")
	badRangeRec := httptest.NewRecorder()
	app.ServeHTTP(badRangeRec, badRangeReq)
	if badRangeRec.Code != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("expected 416, got %d", badRangeRec.Code)
	}

	// DisableRanges ignores Range header and emits Accept-Ranges: none; DisableETag omits ETag.
	noRangeReq := httptest.NewRequest(http.MethodGet, "/noranges/assets/plain.txt", nil)
	noRangeReq.Header.Set("Range", "bytes=0-4")
	noRangeRec := httptest.NewRecorder()
	app.ServeHTTP(noRangeRec, noRangeReq)
	if noRangeRec.Code != http.StatusOK || noRangeRec.Body.String() != payload {
		t.Fatalf("expected full 200 response when ranges disabled, got %d len=%d", noRangeRec.Code, noRangeRec.Body.Len())
	}
	if noRangeRec.Header().Get("Accept-Ranges") != "none" {
		t.Fatalf("expected Accept-Ranges: none, got %q", noRangeRec.Header().Get("Accept-Ranges"))
	}
	if noRangeRec.Header().Get("ETag") != "" {
		t.Fatalf("expected no ETag when DisableETag is true, got %q", noRangeRec.Header().Get("ETag"))
	}
}

func TestStaticSPAFallbackPreservesAPIErrors(t *testing.T) {
	fsys := fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html><div id='app'>SPA</div>")},
		"assets/app.js": {Data: []byte("export const ok = true;")},
	}

	app := forest.New(nil)
	app.Router().GET("/api/greetings/:name", func(c *forest.Ctx) error {
		return c.OK(map[string]string{"hello": c.Param("name")})
	})
	forest.MountStatic(app.Router(), "/", fsys, forest.StaticConfig{
		IndexCacheControl: "no-cache",
		CacheControl:      "public, max-age=3600",
		SPA: &forest.SPAPolicy{
			Index:                 "index.html",
			ExcludePrefixes:       []string{"/api"},
			ExcludeFileExtensions: true,
			RequireHTMLAccept:     true,
		},
	})
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// Existing API route succeeds with JSON.
	apiOK := httptest.NewRecorder()
	app.ServeHTTP(apiOK, httptest.NewRequest(http.MethodGet, "/api/greetings/Cedar", nil))
	if apiOK.Code != http.StatusOK || !strings.Contains(apiOK.Body.String(), `"hello":"Cedar"`) {
		t.Fatalf("expected API 200, got %d %s", apiOK.Code, apiOK.Body.String())
	}

	// Missing API route produces a JSON 404 API error, NOT index.html.
	apiMissReq := httptest.NewRequest(http.MethodGet, "/api/unknown", nil)
	apiMissReq.Header.Set("Accept", "text/html,application/json")
	apiMiss := httptest.NewRecorder()
	app.ServeHTTP(apiMiss, apiMissReq)
	if apiMiss.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing API route, got %d %s", apiMiss.Code, apiMiss.Body.String())
	}
	if strings.Contains(apiMiss.Body.String(), "SPA") || !strings.Contains(apiMiss.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("expected JSON API error for /api/unknown, got ct=%q body=%q", apiMiss.Header().Get("Content-Type"), apiMiss.Body.String())
	}

	// Client-side SPA route (including one whose prefix merely starts with "/api" letters like "/apiculture") falls back to index.html.
	for _, spaPath := range []string{"/dashboard/trails/42", "/apiculture"} {
		req := httptest.NewRequest(http.MethodGet, spaPath, nil)
		req.Header.Set("Accept", "text/html,application/xhtml+xml")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "SPA") {
			t.Fatalf("expected SPA fallback for %q, got %d %q", spaPath, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("expected IndexCacheControl on SPA fallback, got %q", rec.Header().Get("Cache-Control"))
		}
	}

	// Missing static asset with extension does NOT return index.html.
	missAssetReq := httptest.NewRequest(http.MethodGet, "/assets/missing.js", nil)
	missAssetReq.Header.Set("Accept", "text/html,*/*")
	missAsset := httptest.NewRecorder()
	app.ServeHTTP(missAsset, missAssetReq)
	if missAsset.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for missing asset extension, got %d", missAsset.Code)
	}

	// JSON-only client requesting unknown route does NOT receive HTML fallback when RequireHTMLAccept is true.
	jsonClientReq := httptest.NewRequest(http.MethodGet, "/dashboard/settings", nil)
	jsonClientReq.Header.Set("Accept", "application/json")
	jsonClientRec := httptest.NewRecorder()
	app.ServeHTTP(jsonClientRec, jsonClientReq)
	if jsonClientRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for Accept: application/json, got %d", jsonClientRec.Code)
	}
}
