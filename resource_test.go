package forest_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest"
	foresttest "github.com/nuulabhq/goforest/testing"
)

func ExampleResource() {
	type Book struct {
		Title string `json:"title" validate:"required"`
	}
	app := forest.New(nil)
	forest.Resource(app.Router().Pipes(forest.TrimStringsPipe()), "/books", forest.ResourceHandlers{
		Create: forest.StrictJSON(func(c *forest.Ctx, b Book) (Book, error) {
			return b, nil
		}),
	})
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/books", strings.NewReader(`{"title":"  Walden "}`)))
	fmt.Println(rec.Code, rec.Body.String())
	// Output: 201 {"title":"Walden"}
}

func TestResourceHandlers(t *testing.T) {
	app := forest.New(nil)
	forest.Resource(app.Router().Group("/api"), "/books/", forest.ResourceHandlers{
		List: forest.HandleNoBody(func(c *forest.Ctx) (forest.Page[string], error) {
			return forest.Paginate(c, []string{"birch", "cedar", "elm"})
		}),
		Get: func(w http.ResponseWriter, req *http.Request) {
			fmt.Fprint(w, "read "+req.PathValue("id"))
		},
		Create: forest.StrictJSON(func(c *forest.Ctx, b map[string]int) (int, error) {
			return b["id"], nil
		}),
		Update: func(c *forest.Ctx) error { return c.OK("wrote " + c.Param("id")) },
		Delete: func(c *forest.Ctx) error { return c.NoContent() },
	})
	forest.Resource(app.Router(), "/public", forest.ResourceHandlers{
		List: func(c *forest.Ctx) error { return c.OK("public") },
	})
	foresttest.TestResource(t, app,
		foresttest.ResourceCase{Method: "GET", Path: "/api/books?page=2&per_page=1", Status: 200, Contains: `"items":["cedar"]`},
		foresttest.ResourceCase{Method: "GET", Path: "/api/books/42", Status: 200, Contains: "read 42"},
		foresttest.ResourceCase{Method: "POST", Path: "/api/books", Body: `{"id":23}`, Status: 201, Contains: "23"},
		foresttest.ResourceCase{Method: "PUT", Path: "/api/books/42", Status: 200, Contains: "wrote 42"},
		foresttest.ResourceCase{Method: "DELETE", Path: "/api/books/42", Status: 204},
		foresttest.ResourceCase{Method: "GET", Path: "/public", Status: 200},
		foresttest.ResourceCase{Method: "POST", Path: "/public", Status: 405},
		foresttest.ResourceCase{Method: "GET", Path: "/public/42", Status: 404},
	)
	for _, route := range app.Routes() {
		if route.Method == "POST" && route.Path == "/api/books" {
			if route.ReqType != reflect.TypeFor[map[string]int]() || route.ResType != reflect.TypeFor[int]() {
				t.Fatalf("lost typed route metadata: %+v", route)
			}
			return
		}
	}
	t.Fatal("missing POST route")
}

func TestTenantResourceGuard(t *testing.T) {
	app := forest.New(nil)
	r := app.Router().Group("/tenants/{tenant}")
	resolve := func(c *forest.Ctx) (string, error) {
		switch c.Header("Authorization") {
		case "Bearer west":
			return "west", nil
		case "Bearer empty":
			return " ", nil
		default:
			return "", forest.Unauthorized("no session")
		}
	}
	calls := 0
	read := func(c *forest.Ctx) error {
		calls++
		return c.OK(c.Param("tenant") + ":" + c.Param("id"))
	}
	forest.TenantResource(r, "/books", "tenant", resolve, forest.ResourceHandlers{
		List: read, Get: read, Delete: read, Update: read,
		Create: forest.StrictJSON(func(c *forest.Ctx, book string) (string, error) {
			calls++
			return book, nil
		}),
	})
	r.GET("/outside", func(c *forest.Ctx) error { return c.OK("ok") })
	headers := map[string]string{"Authorization": "Bearer west", "X-Tenant": "east"}
	foresttest.TestResource(t, app,
		foresttest.ResourceCase{Method: "GET", Path: "/tenants/east/outside", Status: 200},
		foresttest.ResourceCase{Method: "GET", Path: "/tenants/west/books", Status: 401},
		foresttest.ResourceCase{Method: "GET", Path: "/tenants/west/books", Headers: map[string]string{"Authorization": "Bearer empty"}, Status: 401},
		foresttest.ResourceCase{Method: "GET", Path: "/tenants/east/books", Headers: headers, Status: 404},
		foresttest.ResourceCase{Method: "GET", Path: "/tenants/east/books/42", Headers: headers, Status: 404},
		foresttest.ResourceCase{Method: "PUT", Path: "/tenants/east/books/42", Headers: headers, Status: 404},
		foresttest.ResourceCase{Method: "DELETE", Path: "/tenants/east/books/42", Headers: headers, Status: 404},
		foresttest.ResourceCase{Method: "POST", Path: "/tenants/east/books", Body: "bad", Headers: headers, Status: 404},
		foresttest.ResourceCase{Method: "POST", Path: "/tenants/west/books", Body: "bad", Headers: headers, Status: 400},
		foresttest.ResourceCase{Method: "GET", Path: "/tenants/west/books/42", Headers: headers, Status: 200, Contains: "west:42"},
	)
	if calls != 1 {
		t.Fatalf("handler ran %d times", calls)
	}
}

func TestTenantResourceInvalidRegistration(t *testing.T) {
	for _, path := range []string{"/books", "/:org/:org/books", "/:org/*books", "/x/:id"} {
		t.Run(path, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("accepted unsafe route")
				}
			}()
			param := "org"
			if path == "/x/:id" {
				param = "id"
			}
			forest.TenantResource(forest.New(nil).Router(), path, param,
				func(*forest.Ctx) (string, error) { return "x", nil }, forest.ResourceHandlers{})
		})
	}
}

func TestPaginate(t *testing.T) {
	page := func(query string, items []int) (forest.Page[int], error) {
		r := httptest.NewRequest("GET", "/?"+query, nil)
		return forest.Paginate(forest.NewCtx(httptest.NewRecorder(), r), items)
	}
	result, err := page("", nil)
	if err != nil || result.Items == nil || result.TotalPages != 0 || result.PerPage != 20 || result.Page != 1 || result.HasNext || result.HasPrev {
		t.Errorf("empty page: %+v, %v", result, err)
	}
	numbers := []int{1, 2, 3}
	result, err = page("page=1&per_page=2", numbers)
	if err != nil || len(result.Items) != 2 || !result.HasNext || result.HasPrev || result.Total != 3 || result.TotalPages != 2 {
		t.Fatalf("first page: %+v, %v", result, err)
	}
	result.Items[0] = 4
	if numbers[0] != 1 {
		t.Fatal("result aliases source slice")
	}
	result, err = page("page=2&per_page=2", numbers)
	if err != nil || len(result.Items) != 1 || result.Items[0] != 3 || !result.HasPrev || result.HasNext {
		t.Errorf("last page: %+v, %v", result, err)
	}
	result, err = page("per_page=100&page="+strconv.Itoa(int(^uint(0)>>1)), numbers)
	if err != nil || len(result.Items) != 0 || result.HasNext {
		t.Errorf("page past end: %+v, %v", result, err)
	}
	for _, query := range []string{"page=-1", "page=0", "page=", "per_page=a", "per_page=101", "per_page=0", "page=2&page=3", "page=%zz", "page=9223372036854775808"} {
		if _, err := page(query, numbers); err == nil || forest.AsHTTPError(err).Status != 400 {
			t.Errorf("expected 400 for %s, got %v", query, err)
		}
	}
}

type transactionFunc func(context.Context, func(context.Context) error) error

func (fn transactionFunc) Transaction(ctx context.Context, run func(context.Context) error) error {
	return fn(ctx, run)
}

func TestTransactionResult(t *testing.T) {
	type txKey struct{}
	for _, phase := range []string{"success", "begin", "callback", "commit"} {
		t.Run(phase, func(t *testing.T) {
			fail := errors.New(phase)
			db := transactionFunc(func(ctx context.Context, run func(context.Context) error) error {
				if phase == "begin" {
					return fail
				}
				if err := run(context.WithValue(ctx, txKey{}, "inside")); err != nil {
					return err
				}
				if phase == "commit" {
					return fail
				}
				return nil
			})
			got, err := forest.Transaction(t.Context(), db, func(tx context.Context) (string, error) {
				if phase == "callback" {
					return "partial", fail
				}
				return tx.Value(txKey{}).(string), nil
			})
			if phase == "success" {
				if got != "inside" || err != nil {
					t.Fatalf("expected committed value, got %q, %v", got, err)
				}
			} else if got != "" || !errors.Is(err, fail) {
				t.Fatalf("expected zero value and %s error, got %q, %v", phase, got, err)
			}
		})
	}
}
