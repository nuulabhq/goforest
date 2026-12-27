package forest_test

import (
	"bytes"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nuulabhq/goforest"
)

func TestDeclaredSourcesAndTypedNull(t *testing.T) {
	type Payload struct {
		Name    string `json:"name"`
		Secret  string `header:"X-ID"`
		Team    string `query:"team"`
		Session string `cookie:"sid"`
	}
	app := forest.New(nil)
	defer app.Close(t.Context())
	bind := func(c *forest.Ctx, in Payload) (forest.TextResponse, error) {
		return forest.TextResponse{Body: in.Name + "/" + in.Secret + "/" + in.Team + "/" + in.Session}, nil
	}
	app.Router().POST("/standard", forest.Handle(bind))
	app.Router().POST("/strict", forest.HandleJSON(bind))
	app.Router().POST("/null", forest.HandleNoBody(func(*forest.Ctx) (*Payload, error) { return nil, nil }))
	app.Router().POST("/body", forest.Handle(func(*forest.Ctx, forest.JSONBody[Payload]) (Payload, error) { return Payload{}, nil }))
	for _, path := range []string{"/standard", "/strict"} {
		r := httptest.NewRequest("POST", path, strings.NewReader(`{"name":"ok","Secret":"wrong","Team":"wrong","Session":"wrong"}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != 201 || w.Body.String() != "ok///" {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest("POST", "/null", nil))
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != "null" {
		t.Fatalf("typed nil response: %d %q", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/body", strings.NewReader(strings.Repeat(" ", 1<<20)+"{}"))
	r.ContentLength = -1
	app.ServeHTTP(w, r)
	if w.Code != 413 {
		t.Fatalf("oversized chunked JSON body: %d", w.Code)
	}
}
func TestOperationVariantsKeepIndividualContracts(t *testing.T) {
	type Selection struct {
		Title string `json:"title" form:"name"`
	}
	app := forest.New(nil)
	defer app.Close(t.Context())
	app.Router().POST("/doc/{id:uint}", forest.Handle(func(*forest.Ctx, Selection) (Selection, error) { return Selection{}, nil })).ContentType("application/json").Name("doc.json")
	app.Router().POST("/doc/{id:uint}", forest.Handle(func(*forest.Ctx, forest.Form[Selection]) (forest.TextResponse, error) {
		return forest.TextResponse{}, nil
	})).ContentType("application/x-www-form-urlencoded").Name("doc.form")
	if err := app.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	spec := app.OpenAPISpec()
	op := spec["paths"].(map[string]map[string]any)["/doc/{id}"]["post"].(map[string]any)
	variants := op["x-forest-variants"].([]map[string]any)
	if len(variants) != 2 || variants[0]["operationId"] != "doc.json" || variants[1]["operationId"] != "doc.form" || op["x-forest-constraints"].(map[string]string)["id"] != "uint" {
		t.Fatalf("missing metadata: %v", op)
	}
	media := func(o map[string]any) map[string]any {
		return o["requestBody"].(map[string]any)["content"].(map[string]any)
	}
	if len(media(variants[0])) != 1 || len(media(op)) != 2 {
		t.Fatalf("contract aliasing: %v", op)
	}
}
func TestEarlyFlushAndRepeatedContentEncoding(t *testing.T) {
	app := forest.New(nil).Use(forest.Compress(forest.CompressConfig{MinSize: 1}), forest.Decompress(forest.DecompressConfig{MaxWireBytes: math.MaxInt64, MaxDecodedBytes: math.MaxInt64}))
	defer app.Close(t.Context())
	app.Router().POST("/", func(c *forest.Ctx) error {
		c.Response().(http.Flusher).Flush()
		_, err := io.Copy(c.Response(), c.Request().Body)
		return err
	})
	r := httptest.NewRequest("POST", "/", bytes.NewReader(gzipBytes(t, []byte("hello"))))
	r.Header.Add("Content-Encoding", "identity")
	r.Header.Add("Content-Encoding", "gzip")
	r.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	app.ServeHTTP(w, r)
	if !w.Flushed || w.Body.String() != "hello" || w.Result().Header.Get("Content-Encoding") != "" {
		t.Fatalf("response %d %q %v", w.Code, w.Body.String(), w.Header())
	}
}
func TestStaticListingAndMissingSubpath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "app.js"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	app := forest.New(nil)
	defer app.Close(t.Context())
	forest.MountStatic(app.Router(), "/files", os.DirFS(dir))
	forest.MountStatic(app.Router(), "/dir", fstest.MapFS{"file:local": {Data: []byte("ok")}}, forest.StaticConfig{DirectoryListing: true})
	w := httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest("GET", "/dir/", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `href="./file:local"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	app.ServeHTTP(w, httptest.NewRequest("GET", "/files/app.js/missing", nil))
	if w.Code != 404 {
		t.Fatal(w.Code, w.Body.String())
	}
}
