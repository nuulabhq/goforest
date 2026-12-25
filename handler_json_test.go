package forest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest"
	foresttest "github.com/nuulabhq/goforest/testing"
)

func ExampleHandleJSON() {
	type Order struct {
		Quantity int `json:"quantity" validate:"required,min=1,max=10"`
	}
	app := forest.New(nil)
	app.Router().POST("/orders", forest.HandleJSON(func(c *forest.Ctx, order Order) (Order, error) {
		return order, nil
	}))

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/orders", strings.NewReader(`{"quantity":3}`)))
	fmt.Println(rec.Code, rec.Body.String())
	// Output: 201 {"quantity":3}
}

func TestStrictJSONInput(t *testing.T) {
	type Input struct {
		Count int `json:"count" validate:"required,min=1,max=10"`
	}
	ta := foresttest.New(t, nil)
	r := ta.App().Router()
	calls := 0
	r.POST("/typed", forest.HandleJSON(func(c *forest.Ctx, in Input) (Input, error) {
		calls++
		return in, nil
	}))
	r.POST("/manual", func(c *forest.Ctx) error {
		var in Input
		if err := c.BindJSONStrict(&in); err != nil {
			return err
		}
		calls++
		return c.Created(in)
	})

	for _, path := range []string{"/typed", "/manual"} {
		calls = 0
		for _, body := range []string{
			"", " \t\n", " null\r", `{"count":`, `[]`, `{"count":"2"}`, `{"count":2.5}`,
			`{"count":2}{}`, `{"count":2} null`, `{"count":2}x`, "{\"count\":2}\u00a0",
		} {
			ta.Post(path).Body("application/json", []byte(body)).Do().
				ExpectStatus(400).ExpectBodyContains(`"code":"bad_request"`)
		}
		for body, rule := range map[string]string{
			`{}`: "required", `{"count":0}`: "required", `{"count":-1}`: "min", `{"count":11}`: "max",
		} {
			ta.Post(path).Body("application/json", []byte(body)).Do().
				ExpectStatus(400).ExpectBodyContains(`"code":"bad_request"`).
				ExpectBodyContains(`"field":"count"`).ExpectBodyContains(`"rule":"` + rule + `"`)
		}
		if calls != 0 {
			t.Fatalf("%s accepted %d invalid requests", path, calls)
		}
		ta.Post(path).Body("", []byte(" \t{\"count\":2,\"extra\":true}\r\n")).Do().
			ExpectStatus(201).ExpectBodyContains(`"count":2`)
		if calls != 1 {
			t.Fatalf("%s ran %d times for valid input", path, calls)
		}
	}
}

func TestHandleJSONPipeline(t *testing.T) {
	type Input struct {
		ID   int    `path:"id" json:"-" validate:"required"`
		Copy bool   `query:"copy" json:"-"`
		User string `header:"X-User" json:"-" validate:"required"`
		Name string `json:"name" validate:"required,max=3"`
	}
	type Output struct {
		Message string `json:"message"`
	}
	ta := foresttest.New(t, nil)
	r := ta.App().Router()
	var got Input
	handler := forest.HandleJSON(func(c *forest.Ctx, in Input) (Output, error) {
		got = in
		return Output{Message: in.Name}, nil
	})
	r.POST("/items/:id", handler).Pipes(forest.TrimStringsPipe()).Guards(forest.GuardFunc(func(c *forest.Ctx) (bool, error) {
		if c.Header("X-User") == "" {
			return false, forest.Unauthorized("missing user")
		}
		return true, nil
	}))
	r.PUT("/items/:id", handler)

	body := strings.NewReader("invalid")
	rec := httptest.NewRecorder()
	ta.App().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/items/2", body))
	if rec.Code != 401 || int64(body.Len()) != body.Size() {
		t.Fatalf("guard must run before binding, got HTTP %d with %d bytes unread", rec.Code, body.Len())
	}
	ta.Post("/items/2").Query("copy", "true").Header("X-User", "lee").
		JSON(map[string]string{"name": "  Oak  "}).Do().ExpectStatus(201).ExpectBodyContains(`"message":"Oak"`)
	if got != (Input{ID: 2, Copy: true, User: "lee", Name: "Oak"}) {
		t.Fatalf("unexpected bound input: %+v", got)
	}
	ta.Put("/items/2").Header("X-User", "lee").JSON(map[string]string{"name": "Elm"}).Do().ExpectStatus(200)
	paths := ta.App().OpenAPISpec()["paths"].(map[string]map[string]any)
	op := paths["/items/{id}"]["post"].(map[string]any)
	if op["requestBody"] == nil || op["responses"].(map[string]any)["201"] == nil {
		t.Fatalf("missing typed request or response in OpenAPI: %v", op)
	}
}

func TestJSONBindingCompatibility(t *testing.T) {
	type Input struct {
		Name string `json:"name"`
	}
	ta := foresttest.New(t, nil)
	r := ta.App().Router()
	echo := func(c *forest.Ctx, in Input) (Input, error) { return in, nil }
	r.POST("/regular", forest.Handle(echo))
	r.POST("/strict", forest.HandleJSON(echo))
	r.POST("/limited", forest.HandleJSON(echo)).Use(forest.BodyLimit(2))
	r.POST("/manual", func(c *forest.Ctx) error {
		var in Input
		if err := c.BindJSON(&in); err != nil {
			return err
		}
		return c.Created(in)
	})

	ta.Post("/regular").Do().ExpectStatus(201)
	for _, path := range []string{"/regular", "/manual"} {
		ta.Post(path).Body("application/json", []byte(`{"name":"one"} {"name":"two"}`)).Do().
			ExpectStatus(201).ExpectBodyContains(`"name":"one"`)
		ta.Post(path).Body("application/json", []byte("null")).Do().ExpectStatus(201)
	}
	ta.Post("/strict").Do().ExpectStatus(400)
	ta.Post("/strict").Body("application/json", []byte("null")).Do().ExpectStatus(400)
	ta.Post("/strict").JSON(Input{}).Do().ExpectStatus(201)
	// An otherwise valid prefix must not mask a body read error.
	ta.Post("/limited").Body("application/json", []byte("{} ")).Do().ExpectStatus(400)
}
