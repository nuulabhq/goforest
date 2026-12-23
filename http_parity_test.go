package forest_test

import (
	"bytes"
	"compress/zlib"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
)

type versionedHTTPController struct{}

func (versionedHTTPController) Routes(r *forest.Router) {
	// Inherits DefaultVersion ("1") -> /api/v1/default
	r.GET("/default", func(c *forest.Ctx) error {
		return c.OK(map[string]string{"route": "default"})
	})
	// Multi-version -> /api/v1/items AND /api/v2/items
	r.GET("/items", func(c *forest.Ctx) error {
		return c.OK(map[string]string{"route": "items"})
	}).Versions("1", "2")
	// VersionNeutral -> /api/status (no /v1/)
	r.GET("/status", func(c *forest.Ctx) error {
		return c.OK(map[string]string{"route": "neutral"})
	}).Version(forest.VersionNeutral)
	// Router-level versioning -> /api/v3/beta
	v3 := r.Group("/beta").Version("3")
	v3.GET("/ping", func(c *forest.Ctx) error {
		return c.OK(map[string]string{"route": "v3-beta"})
	})
}

func TestHTTPVersioningNeutralMultiAndGlobalPrefixOrder(t *testing.T) {
	mod := forest.NewModule("api").Controllers(versionedHTTPController{})
	app := forest.New(
		[]*forest.Module{mod},
		forest.WithGlobalPrefix("/api"),
		forest.WithVersioning(forest.VersioningConfig{
			Type:           forest.VersionURI,
			Prefix:         "v",
			DefaultVersion: "1",
		}),
	)
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	checks := []struct {
		path   string
		status int
	}{
		{"/api/v1/default", http.StatusOK},
		{"/api/default", http.StatusNotFound},
		{"/api/v1/items", http.StatusOK},
		{"/api/v2/items", http.StatusOK},
		{"/api/status", http.StatusOK},
		{"/api/v1/status", http.StatusNotFound},
		{"/api/v3/beta/ping", http.StatusOK},
		{"/health", http.StatusOK}, // built-in health stays neutral
	}
	for _, tc := range checks {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.status {
			t.Errorf("GET %s: got %d, want %d (body=%s)", tc.path, rec.Code, tc.status, rec.Body.String())
		}
	}
}

func TestHTTPHeaderVersioningMultiAndNeutral(t *testing.T) {
	mod := forest.NewModule("hdr").Controllers(forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/books", func(c *forest.Ctx) error { return c.Text(200, "v1-or-v2") }).Versions("1", "2")
		r.GET("/books", func(c *forest.Ctx) error { return c.Text(200, "v3") }).Version("3")
		r.GET("/about", func(c *forest.Ctx) error { return c.Text(200, "neutral") }).Version(forest.VersionNeutral)
	}))
	app := forest.New(
		[]*forest.Module{mod},
		forest.WithVersioning(forest.VersioningConfig{
			Type:   forest.VersionHeader,
			Header: "X-API-Version",
		}),
	)
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	for _, tc := range []struct {
		path, ver, want string
	}{
		{"/books", "1", "v1-or-v2"},
		{"/books", "2", "v1-or-v2"},
		{"/books", "3", "v3"},
		{"/about", "99", "neutral"},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		req.Header.Set("X-API-Version", tc.ver)
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != 200 || rec.Body.String() != tc.want {
			t.Errorf("GET %s (v=%s): got %d %q, want 200 %q", tc.path, tc.ver, rec.Code, rec.Body.String(), tc.want)
		}
	}
}

func TestSignedCookiesCompressionDeflateAndFilter(t *testing.T) {
	const oldSecret = "old-cookie-secret"
	const newSecret = "new-cookie-secret"

	mod := forest.NewModule("cookies").Controllers(forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/set", func(c *forest.Ctx) error {
			c.SetSignedCookie(&http.Cookie{Name: "uid", Value: "user_42", Path: "/"}, oldSecret)
			return c.OK(map[string]bool{"set": true})
		})
		r.GET("/read", func(c *forest.Ctx) error {
			uid, err := c.SignedCookie("uid", newSecret, oldSecret)
			if err != nil {
				return forest.Unauthorized("bad cookie: %v", err)
			}
			return c.OK(map[string]any{"uid": uid, "count": len(c.Cookies())})
		})
		r.GET("/clear", func(c *forest.Ctx) error {
			c.ClearCookie("uid")
			return c.NoContent()
		})
		r.GET("/big", func(c *forest.Ctx) error {
			return c.Text(200, strings.Repeat("forest-deflate-payload-", 100))
		})
		r.GET("/skip", func(c *forest.Ctx) error {
			return c.Text(200, strings.Repeat("skip-compress-", 100))
		})
	}))

	app := forest.New([]*forest.Module{mod}).Use(forest.Compress(forest.CompressConfig{
		MinSize: 64,
		Filter: func(c *forest.Ctx) bool {
			return c.Path() != "/skip"
		},
	}))
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// 1. Set signed cookie -> read with rotated secrets
	setRec := httptest.NewRecorder()
	app.ServeHTTP(setRec, httptest.NewRequest(http.MethodGet, "/set", nil))
	cookies := setRec.Result().Cookies()
	if len(cookies) != 1 || !strings.HasPrefix(cookies[0].Value, "s:") {
		t.Fatalf("expected signed cookie, got %+v", cookies)
	}

	readReq := httptest.NewRequest(http.MethodGet, "/read", nil)
	readReq.AddCookie(cookies[0])
	readRec := httptest.NewRecorder()
	app.ServeHTTP(readRec, readReq)
	if readRec.Code != 200 || !strings.Contains(readRec.Body.String(), `"uid":"user_42"`) {
		t.Fatalf("expected verified signed cookie, got %d %s", readRec.Code, readRec.Body.String())
	}

	// Tampered signed cookie rejected
	tampered := *cookies[0]
	tampered.Value += "X"
	badReq := httptest.NewRequest(http.MethodGet, "/read", nil)
	badReq.AddCookie(&tampered)
	badRec := httptest.NewRecorder()
	app.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for tampered signed cookie, got %d", badRec.Code)
	}

	// Clear cookie sets Max-Age=-1
	clearRec := httptest.NewRecorder()
	app.ServeHTTP(clearRec, httptest.NewRequest(http.MethodGet, "/clear", nil))
	cleared := clearRec.Result().Cookies()
	if len(cleared) != 1 || cleared[0].MaxAge >= 0 {
		t.Fatalf("expected expired cookie, got %+v", cleared)
	}

	// 2. Deflate compression negotiated via q-values
	defReq := httptest.NewRequest(http.MethodGet, "/big", nil)
	defReq.Header.Set("Accept-Encoding", "gzip;q=0.4, deflate;q=1.0")
	defRec := httptest.NewRecorder()
	app.ServeHTTP(defRec, defReq)
	if defRec.Header().Get("Content-Encoding") != "deflate" {
		t.Fatalf("expected deflate encoding, got %q", defRec.Header().Get("Content-Encoding"))
	}
	zr, err := zlib.NewReader(bytes.NewReader(defRec.Body.Bytes()))
	if err != nil {
		t.Fatalf("zlib.NewReader: %v", err)
	}
	plain, _ := io.ReadAll(zr)
	_ = zr.Close()
	if !strings.HasPrefix(string(plain), "forest-deflate-payload-") {
		t.Fatalf("unexpected decompressed deflate body: %q", string(plain[:32]))
	}

	// 3. Filter skips compression on /skip
	skipReq := httptest.NewRequest(http.MethodGet, "/skip", nil)
	skipReq.Header.Set("Accept-Encoding", "gzip, deflate")
	skipRec := httptest.NewRecorder()
	app.ServeHTTP(skipRec, skipReq)
	if skipRec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("expected Filter to skip compression, got %q", skipRec.Header().Get("Content-Encoding"))
	}
}

type trackingReadCloser struct {
	*bytes.Reader
	closed atomic.Bool
}

func (t *trackingReadCloser) Close() error {
	t.closed.Store(true)
	return nil
}

func TestUploadsStreamingSSEViewsSerializationAndRawBody(t *testing.T) {
	// Prepare temp views dir for hot-reload + layout testing
	viewDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(viewDir, "layout.html"), []byte(`<html><body><h1>{{.Title}}</h1>{{.Content}}</body></html>`), 0o644); err != nil {
		t.Fatal(err)
	}
	pagePath := filepath.Join(viewDir, "page.html")
	if err := os.WriteFile(pagePath, []byte(`<p>version-1</p>`), 0o644); err != nil {
		t.Fatal(err)
	}
	ve, err := forest.NewViewsDir(viewDir, nil, true, "*.html")
	if err != nil {
		t.Fatalf("NewViewsDir: %v", err)
	}

	type userDTO struct {
		ID       string `json:"id"`
		Email    string `json:"email" groups:"public,admin"`
		Password string `json:"password" serialize:"-"`
		Secret   string `json:"secret" groups:"admin"`
	}
	type webhookReq struct {
		Action string `json:"action"`
	}

	var streamCloser *trackingReadCloser

	mod := forest.NewModule("httpextras").Controllers(forest.ControllerFunc(func(r *forest.Router) {
		r.POST("/upload-fields", func(c *forest.Ctx) error {
			fields, err := c.FileFields(
				forest.FileFieldSpec{
					Name: "avatar", MaxCount: 1, Required: true,
					Config: forest.FileUploadConfig{AllowedMIME: []string{"text/plain"}, SniffMIME: true},
				},
				forest.FileFieldSpec{Name: "docs", MaxCount: 2},
			)
			if err != nil {
				return err
			}
			return c.OK(map[string]int{"avatar": len(fields["avatar"]), "docs": len(fields["docs"])})
		})
		r.POST("/upload-any", func(c *forest.Ctx) error {
			files, err := c.AnyFiles(forest.FileUploadConfig{MaxCount: 5})
			if err != nil {
				return err
			}
			return c.OK(map[string]int{"total": len(files)})
		})
		r.POST("/upload-stream", func(c *forest.Ctx) error {
			var names []string
			err := c.StreamFiles(func(part *forest.StreamedPart) error {
				_, _ = io.Copy(io.Discard, part.Reader)
				names = append(names, part.Field+":"+part.Filename)
				return nil
			})
			if err != nil {
				return err
			}
			return c.OK(map[string]any{"parts": names})
		})
		r.GET("/streamable", func(c *forest.Ctx) error {
			streamCloser = &trackingReadCloser{Reader: bytes.NewReader([]byte("col1,col2\n1,2\n"))}
			return c.SendStream(forest.NewStreamableFile(
				streamCloser,
				forest.WithStreamType("text/csv"),
				forest.WithStreamFilename("report.csv"),
				forest.WithStreamLength(14),
			))
		})
		r.GET("/ndjson", func(c *forest.Ctx) error {
			return c.StreamNDJSON(func(emit func(v any) error) error {
				if err := emit(map[string]int{"seq": 1}); err != nil {
					return err
				}
				return emit(map[string]int{"seq": 2})
			})
		})
		r.GET("/sse", func(c *forest.Ctx) error {
			last := c.LastEventID()
			stream, err := c.SSE()
			if err != nil {
				return err
			}
			ch := make(chan forest.SSEEvent, 2)
			ch <- forest.SSEEvent{ID: "ev-2", Event: "update", Data: "after:" + last, Retry: 3 * time.Second}
			close(ch)
			return stream.StreamChannel(c.Context(), ch)
		})
		r.GET("/view", func(c *forest.Ctx) error {
			return c.RenderLayout(200, "layout.html", "page.html", map[string]any{"Title": "Forest"})
		})
		r.GET("/user", forest.HandleNoBody(func(c *forest.Ctx) (userDTO, error) {
			return userDTO{ID: "u1", Email: "a@b.com", Password: "secret-password", Secret: "admin-only"}, nil
		})).Interceptors(forest.SerializeInterceptor("public"))
		r.POST("/raw-typed", forest.Handle(func(c *forest.Ctx, req webhookReq) (map[string]any, error) {
			return map[string]any{"action": req.Action, "raw_len": len(c.RawBody())}, nil
		})).Use(forest.RawBody(1024))
	}))

	app := forest.New([]*forest.Module{mod}, forest.WithViews(ve))
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// 1. Multi-field upload + SniffMIME rejects spoofed PNG header on HTML body
	makeMultipart := func(parts []struct{ field, name, ct, body string }) (*bytes.Buffer, string) {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		for _, p := range parts {
			hdr := make(textproto.MIMEHeader)
			hdr.Set("Content-Disposition", `form-data; name="`+p.field+`"; filename="`+p.name+`"`)
			hdr.Set("Content-Type", p.ct)
			pw, _ := w.CreatePart(hdr)
			_, _ = pw.Write([]byte(p.body))
		}
		_ = w.Close()
		return &buf, w.FormDataContentType()
	}

	// Spoofed MIME test: HTML bytes claiming text/plain -> SniffMIME detects text/html -> 422!
	spoofBuf, spoofCT := makeMultipart([]struct{ field, name, ct, body string }{
		{"avatar", "evil.txt", "text/plain", "<html><script>alert(1)</script></html>"},
	})
	spoofReq := httptest.NewRequest(http.MethodPost, "/upload-fields", spoofBuf)
	spoofReq.Header.Set("Content-Type", spoofCT)
	spoofRec := httptest.NewRecorder()
	app.ServeHTTP(spoofRec, spoofReq)
	if spoofRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected SniffMIME to reject spoofed HTML as 422, got %d %s", spoofRec.Code, spoofRec.Body.String())
	}

	// Valid multi-field upload
	okBuf, okCT := makeMultipart([]struct{ field, name, ct, body string }{
		{"avatar", "hi.txt", "application/octet-stream", "hello plain text"},
		{"docs", "a.txt", "text/plain", "doc-a"},
		{"docs", "b.txt", "text/plain", "doc-b"},
	})
	okReq := httptest.NewRequest(http.MethodPost, "/upload-fields", okBuf)
	okReq.Header.Set("Content-Type", okCT)
	okRec := httptest.NewRecorder()
	app.ServeHTTP(okRec, okReq)
	if okRec.Code != 200 || !strings.Contains(okRec.Body.String(), `"docs":2`) {
		t.Fatalf("FileFields failed: %d %s", okRec.Code, okRec.Body.String())
	}

	// AnyFiles + StreamFiles
	anyBuf, anyCT := makeMultipart([]struct{ field, name, ct, body string }{
		{"f1", "one.txt", "text/plain", "1"},
		{"f2", "two.txt", "text/plain", "2"},
	})
	anyReq := httptest.NewRequest(http.MethodPost, "/upload-any", bytes.NewReader(anyBuf.Bytes()))
	anyReq.Header.Set("Content-Type", anyCT)
	anyRec := httptest.NewRecorder()
	app.ServeHTTP(anyRec, anyReq)
	if anyRec.Code != 200 || !strings.Contains(anyRec.Body.String(), `"total":2`) {
		t.Fatalf("AnyFiles failed: %d %s", anyRec.Code, anyRec.Body.String())
	}

	strReq := httptest.NewRequest(http.MethodPost, "/upload-stream", bytes.NewReader(anyBuf.Bytes()))
	strReq.Header.Set("Content-Type", anyCT)
	strRec := httptest.NewRecorder()
	app.ServeHTTP(strRec, strReq)
	if strRec.Code != 200 || !strings.Contains(strRec.Body.String(), `"f1:one.txt"`) {
		t.Fatalf("StreamFiles failed: %d %s", strRec.Code, strRec.Body.String())
	}

	// 2. StreamableFile + Closer verification
	sfRec := httptest.NewRecorder()
	app.ServeHTTP(sfRec, httptest.NewRequest(http.MethodGet, "/streamable", nil))
	if sfRec.Code != 200 || sfRec.Header().Get("Content-Type") != "text/csv" ||
		!strings.Contains(sfRec.Header().Get("Content-Disposition"), "report.csv") ||
		sfRec.Body.String() != "col1,col2\n1,2\n" || !streamCloser.closed.Load() {
		t.Fatalf("StreamableFile failed: code=%d hdr=%v body=%q closed=%v",
			sfRec.Code, sfRec.Header(), sfRec.Body.String(), streamCloser.closed.Load())
	}

	// 3. StreamNDJSON
	ndRec := httptest.NewRecorder()
	app.ServeHTTP(ndRec, httptest.NewRequest(http.MethodGet, "/ndjson", nil))
	if ndRec.Code != 200 || !strings.Contains(ndRec.Header().Get("Content-Type"), "application/x-ndjson") ||
		strings.TrimSpace(ndRec.Body.String()) != "{\"seq\":1}\n{\"seq\":2}" {
		t.Fatalf("StreamNDJSON failed: %d %q", ndRec.Code, ndRec.Body.String())
	}

	// 4. SSE with ID, Retry, Last-Event-ID, StreamChannel
	sseReq := httptest.NewRequest(http.MethodGet, "/sse", nil)
	sseReq.Header.Set("Last-Event-ID", "ev-1")
	sseRec := httptest.NewRecorder()
	app.ServeHTTP(sseRec, sseReq)
	sseBody := sseRec.Body.String()
	for _, want := range []string{"id: ev-2\n", "event: update\n", "retry: 3000\n", "data: after:ev-1\n"} {
		if !strings.Contains(sseBody, want) {
			t.Fatalf("SSE missing %q in %q", want, sseBody)
		}
	}

	// 5. MVC Views hot-reload + RenderLayout
	v1Rec := httptest.NewRecorder()
	app.ServeHTTP(v1Rec, httptest.NewRequest(http.MethodGet, "/view", nil))
	if !strings.Contains(v1Rec.Body.String(), "<h1>Forest</h1><p>version-1</p>") {
		t.Fatalf("RenderLayout v1 failed: %s", v1Rec.Body.String())
	}
	if err := os.WriteFile(pagePath, []byte(`<p>version-2</p>`), 0o644); err != nil {
		t.Fatal(err)
	}
	v2Rec := httptest.NewRecorder()
	app.ServeHTTP(v2Rec, httptest.NewRequest(http.MethodGet, "/view", nil))
	if !strings.Contains(v2Rec.Body.String(), "<h1>Forest</h1><p>version-2</p>") {
		t.Fatalf("RenderLayout hot-reload failed: %s", v2Rec.Body.String())
	}

	// 6. SerializeInterceptor + serialize:"-"
	serRec := httptest.NewRecorder()
	app.ServeHTTP(serRec, httptest.NewRequest(http.MethodGet, "/user", nil))
	var out map[string]any
	if err := json.Unmarshal(serRec.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal user: %v", err)
	}
	if out["email"] != "a@b.com" || out["password"] != nil || out["secret"] != nil {
		t.Fatalf("SerializeInterceptor leaked/missed fields: %+v", out)
	}

	// 7. RawBody + typed Handle[Req, Res]
	rawBody := `{"action":"invoice.paid"}`
	rawReq := httptest.NewRequest(http.MethodPost, "/raw-typed", strings.NewReader(rawBody))
	rawReq.Header.Set("Content-Type", "application/json")
	rawRec := httptest.NewRecorder()
	app.ServeHTTP(rawRec, rawReq)
	if rawRec.Code != 201 || !strings.Contains(rawRec.Body.String(), `"action":"invoice.paid"`) ||
		!strings.Contains(rawRec.Body.String(), `"raw_len":25`) {
		t.Fatalf("RawBody + typed handler failed: %d %s", rawRec.Code, rawRec.Body.String())
	}
}
