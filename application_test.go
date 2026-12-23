package forest_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nuulabhq/goforest"
	foresttest "github.com/nuulabhq/goforest/testing"
)

func TestCompressionUploadsStaticViewsSerializationHealthAndVersioning(t *testing.T) {
	// 1. HTML ViewEngine + Static fs.FS
	memFS := fstest.MapFS{
		"views/home.html": {Data: []byte(`<html><title>{{.Title}}</title><body>Hello {{.Name}}</body></html>`)},
		"static/app.js":   {Data: []byte(`console.log("forest");`)},
	}
	views, err := forest.NewViews(memFS, nil, "views/*.html")
	if err != nil {
		t.Fatalf("NewViews: %v", err)
	}

	tmpDir := t.TempDir()
	sampleFile := filepath.Join(tmpDir, "report.txt")
	_ = os.WriteFile(sampleFile, []byte("Forest Lumberjack Report"), 0o644)

	type UserView struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Email    string `json:"email" groups:"admin,self"`
		Internal string `json:"internal" groups:"admin"`
	}
	type SlugReq struct {
		Slug string `json:"slug" validate:"required,pattern=^[a-z0-9-]+$"`
	}

	dbHealthy := true
	ctrl := &appFeaturesCtrl{
		staticFS:   memFS,
		sampleFile: sampleFile,
		uploadDir:  tmpDir,
		userView:   UserView{ID: "u1", Name: "Paul", Email: "paul@forest.dev", Internal: "tier-1"},
	}

	// App with Header Versioning, Views, Pluggable HealthChecks, Compress, and TrimStringsPipe
	ta := foresttest.New(t,
		[]*forest.Module{forest.NewModule("features").Controllers(ctrl)},
		forest.WithViews(views),
		forest.WithVersioning(forest.VersioningConfig{
			Type:           forest.VersionHeader,
			Header:         "X-API-Version",
			DefaultVersion: "1",
		}),
		forest.WithHealthChecks(
			forest.HealthCheck("db", func(_ context.Context) error {
				if !dbHealthy {
					return errors.New("connection refused")
				}
				return nil
			}),
		),
	)
	ta.App().Use(forest.Compress(forest.CompressConfig{MinSize: 64}))
	ta.App().UsePipes(forest.TrimStringsPipe())

	// A. Gzip Compression on large response
	compRes := ta.Get("/big").Header("Accept-Encoding", "gzip").Do().
		ExpectStatus(http.StatusOK).
		ExpectHeader("Content-Encoding", "gzip")
	gr, err := gzip.NewReader(bytes.NewReader(compRes.Rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	unzipped, _ := io.ReadAll(gr)
	_ = gr.Close()
	if !strings.Contains(string(unzipped), "pine-timber") {
		t.Fatalf("unexpected gunzipped body: %q", string(unzipped))
	}

	// B. HTML Template Render
	ta.Get("/home").Do().
		ExpectStatus(http.StatusOK).
		ExpectBodyContains("<title>Forest</title>").
		ExpectBodyContains("Hello Gopher")

	// C. Static File Serving & SendFile / Download
	ta.Get("/assets/static/app.js").Do().ExpectStatus(http.StatusOK).ExpectBodyContains(`console.log("forest")`)
	ta.Get("/download").Do().
		ExpectStatus(http.StatusOK).
		ExpectHeaderContains("Content-Disposition", `attachment; filename="lumber.txt"`).
		ExpectBodyContains("Forest Lumberjack Report")

	// D. Multipart File Upload + MIME validation
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", `form-data; name="avatar"; filename="gopher.png"`)
	h.Set("Content-Type", "image/png")
	part, _ := mw.CreatePart(h)
	_, _ = part.Write([]byte("fake-png-bytes"))
	_ = mw.Close()

	ta.Post("/upload").Body(mw.FormDataContentType(), mpBuf.Bytes()).Do().
		ExpectStatus(http.StatusOK).
		ExpectBodyContains(`"filename":"gopher.png"`)

	// E. Group-Based Serialization (public vs admin)
	pubRes := ta.Get("/user-public").Do().ExpectStatus(http.StatusOK).Rec.Body.String()
	if strings.Contains(pubRes, "paul@forest.dev") || strings.Contains(pubRes, "tier-1") {
		t.Fatalf("public view leaked private fields: %s", pubRes)
	}
	admRes := ta.Get("/user-admin").Do().ExpectStatus(http.StatusOK).Rec.Body.String()
	if !strings.Contains(admRes, "paul@forest.dev") || !strings.Contains(admRes, "tier-1") {
		t.Fatalf("admin view missing admin fields: %s", admRes)
	}

	// F. Header API Versioning (default v1 vs X-API-Version: 2)
	ta.Get("/items").Do().ExpectStatus(http.StatusOK).ExpectBodyContains(`"ver":"1"`)
	ta.Get("/items").Header("X-API-Version", "2").Do().ExpectStatus(http.StatusOK).ExpectBodyContains(`"ver":"2"`)

	// G. TrimStringsPipe + pattern= regex validation
	ta.Post("/slug").JSON(SlugReq{Slug: "  pine-tree-1  "}).Do().
		ExpectStatus(http.StatusCreated).
		ExpectBodyContains(`"slug":"pine-tree-1"`)
	ta.Post("/slug").JSON(SlugReq{Slug: "BAD SLUG!"}).Do().ExpectStatus(http.StatusUnprocessableEntity)

	// H. Pluggable Health Checks: 200 when healthy, 503 when unhealthy
	ta.Get("/ready").Do().ExpectStatus(http.StatusOK).ExpectBodyContains(`"status":"ready"`).ExpectBodyContains(`"status":"up"`)
	dbHealthy = false
	ta.Get("/ready").Do().ExpectStatus(http.StatusServiceUnavailable).ExpectBodyContains(`"status":"degraded"`).ExpectBodyContains(`"connection refused"`)

	// I. URI API Versioning (/v1/ping vs /v2/ping)
	uriApp := foresttest.New(t,
		[]*forest.Module{forest.NewModule("ver").Controllers(&uriVerCtrl{})},
		forest.WithVersioning(forest.VersioningConfig{Type: forest.VersionURI, Prefix: "v"}),
	)
	uriApp.Get("/v1/ping").Do().ExpectStatus(http.StatusOK).ExpectBodyContains(`"v":1`)
	uriApp.Get("/v2/ping").Do().ExpectStatus(http.StatusOK).ExpectBodyContains(`"v":2`)
}

type appFeaturesCtrl struct {
	staticFS   fstest.MapFS
	sampleFile string
	uploadDir  string
	userView   any
}

func (c *appFeaturesCtrl) Routes(r *forest.Router) {
	r.GET("/big", func(ctx *forest.Ctx) error {
		return ctx.Text(http.StatusOK, strings.Repeat("pine-timber ", 50))
	})
	r.GET("/home", func(ctx *forest.Ctx) error {
		return ctx.Render(http.StatusOK, "home.html", map[string]string{"Title": "Forest", "Name": "Gopher"})
	})
	r.GET("/assets/*filepath", forest.Static("/assets", c.staticFS))
	r.GET("/download", func(ctx *forest.Ctx) error {
		return ctx.Download(c.sampleFile, "lumber.txt")
	})
	r.POST("/upload", func(ctx *forest.Ctx) error {
		f, err := ctx.File("avatar", forest.FileUploadConfig{
			MaxSize:     1 << 20,
			AllowedMIME: []string{"image/*"},
			AllowedExts: []string{".png", ".jpg"},
		})
		if err != nil {
			return err
		}
		saved, err := f.SaveTo(c.uploadDir)
		if err != nil {
			return err
		}
		return ctx.OK(map[string]any{"filename": f.Filename, "saved": saved, "size": f.Size})
	})
	r.GET("/user-public", func(ctx *forest.Ctx) error {
		return ctx.JSONGroup(http.StatusOK, c.userView, "public")
	})
	r.GET("/user-admin", func(ctx *forest.Ctx) error {
		return ctx.JSONGroup(http.StatusOK, c.userView, "admin")
	})
	r.GET("/items", func(ctx *forest.Ctx) error {
		return ctx.OK(map[string]string{"ver": "1"})
	}).Version("1")
	r.GET("/items", func(ctx *forest.Ctx) error {
		return ctx.OK(map[string]string{"ver": "2"})
	}).Version("2")

	type slugIn struct {
		Slug string `json:"slug" validate:"required,pattern=^[a-z0-9-]+$"`
	}
	r.POST("/slug", forest.Handle(func(_ *forest.Ctx, req slugIn) (map[string]string, error) {
		return map[string]string{"slug": req.Slug}, nil
	}))
}

type uriVerCtrl struct{}

func (c *uriVerCtrl) Routes(r *forest.Router) {
	r.GET("/ping", func(ctx *forest.Ctx) error { return ctx.OK(map[string]int{"v": 1}) }).Version("1")
	r.GET("/ping", func(ctx *forest.Ctx) error { return ctx.OK(map[string]int{"v": 2}) }).Version("2")
}
