package i18n_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/i18n"
)

func TestI18nBundleNegotiationInterpolationAndPluralization(t *testing.T) {
	bundle := i18n.NewBundle("en")
	fsys := fstest.MapFS{
		"en.json": &fstest.MapFile{Data: []byte(`{
			"auth": { "welcome": "Hello, {name}!" },
			"trees": "no trees|1 tree|:count trees"
		}`)},
		"es.yaml": &fstest.MapFile{Data: []byte("auth:\n  welcome: \"Hola, {name}!\"\ntrees: \"sin árboles|1 árbol|:count árboles\"\n")},
	}
	if err := bundle.LoadFS(fsys); err != nil {
		t.Fatalf("LoadFS: %v", err)
	}

	app := forest.New([]*forest.Module{
		i18n.Module(bundle),
		forest.NewModule("web").Controllers(forest.ControllerFunc(func(r *forest.Router) {
			r.GET("/greet", func(c *forest.Ctx) error {
				return c.OK(map[string]string{
					"locale":  i18n.Locale(c),
					"welcome": i18n.T(c, "auth.welcome", map[string]any{"name": "Gopher"}),
					"zero":    i18n.TN(c, "trees", 0),
					"one":     i18n.TN(c, "trees", 1),
					"many":    i18n.TN(c, "trees", 5),
				})
			})
		})),
	}).Use(bundle.Middleware())

	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// 1. Accept-Language q-value prefers es-MX -> base "es"
	req := httptest.NewRequest(http.MethodGet, "/greet", nil)
	req.Header.Set("Accept-Language", "fr;q=0.9, es-MX;q=0.8, en;q=0.5")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	body := rec.Body.String()
	for _, want := range []string{`"locale":"es"`, `"welcome":"Hola, Gopher!"`, `"zero":"sin árboles"`, `"one":"1 árbol"`, `"many":"5 árboles"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected %q in %s", want, body)
		}
	}

	// 2. ?lang=en overrides Accept-Language
	req2 := httptest.NewRequest(http.MethodGet, "/greet?lang=en", nil)
	req2.Header.Set("Accept-Language", "es")
	rec2 := httptest.NewRecorder()
	app.ServeHTTP(rec2, req2)
	if !strings.Contains(rec2.Body.String(), `"welcome":"Hello, Gopher!"`) || !strings.Contains(rec2.Body.String(), `"many":"5 trees"`) {
		t.Fatalf("unexpected ?lang=en response: %s", rec2.Body.String())
	}
}
