package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/examples/trailshop/catalog"
	"github.com/nuulabhq/goforest/examples/trailshop/orders"
)

func check(t *testing.T, app http.Handler, path string, status int, want string) {
	t.Helper()
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	if rec.Code != status {
		t.Fatalf("GET %s returned %d, want %d: %s", path, rec.Code, status, rec.Body)
	}
	if want != "" {
		var got, expected any
		if json.Unmarshal(rec.Body.Bytes(), &got) != nil || json.Unmarshal([]byte(want), &expected) != nil || !reflect.DeepEqual(got, expected) {
			t.Fatalf("GET %s returned %s, want %s", path, rec.Body, want)
		}
	}
}

func TestProductContract(t *testing.T) {
	for name, makeApp := range map[string]func() *forest.App{"single": single, "modular": modular} {
		t.Run(name, func(t *testing.T) {
			app := makeApp()
			defer app.Close(context.Background())
			check(t, app, "/products/mug", 200, `{"sku":"mug","cents":1200}`)
			check(t, app, "/products/missing", 404, `{"code":"not_found","status":404,"message":"unknown product"}`)
		})
	}
}

func TestQuote(t *testing.T) {
	app := modular()
	defer app.Close(context.Background())
	check(t, app, "/orders/quote/mug?quantity=3", 200, `{"total_cents":3600}`)
	check(t, app, "/orders/quote/missing?quantity=1", 404, "")
	check(t, app, "/orders/quote/mug?quantity=", 400, "")
	check(t, app, "/orders/quote/mug", 422, "")
	for _, n := range []string{"0", "-1", "101"} {
		check(t, app, "/orders/quote/mug?quantity="+n, 422, "")
	}
}

type salePrice struct{}

func (salePrice) UnitPrice(sku string) (int, bool) { return 900, sku == "mug" }

func TestReplacePrices(t *testing.T) {
	app := modular()
	defer app.Close(context.Background())
	app.Container().Override(forest.Value[catalog.Prices](salePrice{}))
	check(t, app, "/products/mug", 200, `{"sku":"mug","cents":900}`)
	check(t, app, "/orders/quote/mug?quantity=3", 200, `{"total_cents":2700}`)
}

func TestMissingImport(t *testing.T) {
	// Make the catalog a sibling of orders instead of a direct import.
	app := forest.New([]*forest.Module{catalog.Module(), orders.Module(nil)}, forest.WithStrictModules(true))
	defer app.Close(context.Background())
	if err := app.Init(t.Context()); !errors.Is(err, forest.ErrStrictModuleScope) {
		t.Fatalf("missing catalog import returned %v", err)
	}
}
