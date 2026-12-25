package forest_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nuulabhq/goforest"
	foresttest "github.com/nuulabhq/goforest/testing"
)

func TestStrictJSONFields(t *testing.T) {
	type Field struct {
		X int `json:"x,omitempty"`
	}
	type Input struct {
		Title    string           `json:"title" validate:"required"`
		ID       int              `json:"-" path:"id"`
		Count    int              `query:"count" default:"1"`
		Actor    string           `header:"X-Actor"`
		Items    []*Field         `json:"items"`
		Labels   map[string]Field `json:"labels"`
		Metadata json.RawMessage  `json:"metadata"`
	}
	app := forest.New(nil)
	calls := 0
	app.Router().POST("/book/:id", forest.StrictJSON(func(c *forest.Ctx, input Input) (Input, error) {
		calls++
		if input.ID != 9 || input.Count != 3 || input.Title != "Walden" || input.Actor != "reader" {
			t.Errorf("unexpected input %+v", input)
		}
		return input, nil
	})).Pipes(forest.TrimStringsPipe())
	for _, body := range []string{
		"", "  ", "null", "[]", "{}", `{"title":null}`, `{"title":"  "}`, `{"title":3}`,
		`{"title":"a"} null`, `{"title":"a"} garbage`, `{"title":"a","extra":false}`,
		`{"Title":"a"}`, `{"TITLE":"a"}`, `{"title":"a","Title":"b"}`,
		`{"title":"a","title":"b"}`, `{"title":"a","t\u0069tle":"b"}`,
		`{"title":"a","ID":22}`, `{"title":"a","Actor":"admin"}`, `{"title":"a","Count":42}`,
		`{"title":"a","items":[{"X":1}]}`, `{"title":"a","items":[{"x":1,"x":2}]}`,
		`{"title":"a","labels":{"tag":{"extra":true}}}`, `{"title":"a","metadata":{"q":1,"q":2}}`,
		`{"title":"a","metadata":` + strings.Repeat("[", 128) + strings.Repeat("]", 128) + "}",
		"{\"title\":\"bad\xff\"}",
	} {
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest("POST", "/book/9", strings.NewReader(body)))
		if rec.Code != 400 {
			t.Errorf("body %q: expected 400, got %d %s", body, rec.Code, rec.Body)
		}
	}
	foresttest.TestResource(t, app, foresttest.ResourceCase{
		Method: "POST", Path: "/book/9?count=3", Headers: map[string]string{"X-Actor": "reader"},
		Body:   `{"title":"  Walden ","items":[{"x":3}],"labels":{"Y":{"x":3}},"metadata":{"open":"yes"}}`,
		Status: 201, Contains: `"title":"Walden"`,
	})
	if calls != 1 {
		t.Fatalf("handler ran %d times", calls)
	}
}

type failingBody struct{}

func (failingBody) Read([]byte) (int, error) { return 0, errors.New("read failed") }
func (failingBody) Close() error             { return nil }

func TestStrictJSONBodyLimits(t *testing.T) {
	app := forest.New(nil)
	var calls atomic.Int64
	handler := forest.StrictJSON(func(c *forest.Ctx, v string) (string, error) {
		calls.Add(1)
		return "ok", nil
	})
	app.Router().POST("/limit", handler)
	app.Router().POST("/small", handler).Use(forest.BodyLimit(3))
	app.Router().POST("/guard", handler).Guards(forest.HeaderGuard("Authorization", nil))
	foresttest.TestResource(t, app,
		foresttest.ResourceCase{Method: "POST", Path: "/small", Body: `"ab"`, Status: 413},
		foresttest.ResourceCase{Method: "POST", Path: "/limit", Body: `"` + strings.Repeat("a", 1<<20-2) + `"`, Status: 201},
		foresttest.ResourceCase{Method: "POST", Path: "/limit", Body: `"` + strings.Repeat("a", 1<<20-1) + `"`, Status: 413},
	)
	for path, want := range map[string]int{"/limit": 400, "/guard": 401} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.Body = failingBody{}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: expected %d, got %d", path, want, rec.Code)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("handler ran %d times", calls.Load())
	}
}

func TestStrictJSONEmbeddedFields(t *testing.T) {
	type Common struct {
		Name string `json:"name"`
	}
	type Input struct {
		*Common
		Other Common `json:"other"`
		Next  *Input `json:"next"`
	}
	app := forest.New(nil)
	app.Router().POST("/", forest.StrictJSON(func(c *forest.Ctx, in *Input) (string, error) {
		return in.Name + in.Other.Name + in.Next.Name, nil
	}))
	foresttest.TestResource(t, app,
		foresttest.ResourceCase{Method: "POST", Path: "/", Body: `{"name":"a","other":{"name":"b"},"next":{"name":"c"}}`, Status: 201, Contains: "abc"},
		foresttest.ResourceCase{Method: "POST", Path: "/", Body: `{"name":"a","other":{"name":"b"},"next":{"Name":"c"}}`, Status: 400},
	)
}

func TestStrictOpenAPI(t *testing.T) {
	type Child struct {
		Name string `json:"name" validate:"required"`
	}
	type Body struct {
		ID       string  `path:"id" json:"-"`
		Children []Child `json:"children" validate:"required"`
	}
	app := forest.New(nil)
	save := func(c *forest.Ctx, b Body) (Body, error) { return b, nil }
	app.Router().POST("/strict/:id", forest.StrictJSON(save))
	app.Router().POST("/loose/:id", forest.HandleJSON(save))
	spec := app.OpenAPISpec()
	schemas := spec["components"].(map[string]any)["schemas"].(map[string]any)
	for _, name := range []string{"Child.StrictRequest", "Body.StrictRequest"} {
		schema := schemas[name].(map[string]any)
		if schema["additionalProperties"] != false || schema["required"] == nil {
			t.Errorf("%s missing strict constraints: %v", name, schema)
		}
	}
	if schemas["Body"].(map[string]any)["additionalProperties"] != nil {
		t.Fatal("strict schema applied to permissive endpoint")
	}
	op := spec["paths"].(map[string]map[string]any)["/strict/{id}"]["post"].(map[string]any)
	responses := op["responses"].(map[string]any)
	body, _ := json.Marshal(op["requestBody"])
	if responses["400"] == nil || responses["413"] == nil || !strings.Contains(string(body), "Body.StrictRequest") || len(op["parameters"].([]map[string]any)) != 1 {
		t.Errorf("invalid strict operation: %v", op)
	}
}
