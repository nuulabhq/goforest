package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/nuulabhq/goforest/e2e"
)

func TestExistingMux(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	app := newApp()
	if err := app.Bootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	mux.Handle("/trails", app)
	mux.Handle("/trails/", app)

	api := e2e.StartHandler(t, mux)
	api.Get("/ping").Do().ExpectNoContent()
	api.Get("/trails").Do().ExpectOK().ExpectJSONLen("$", 0)
	api.Put("/trails/cedar").JSON(map[string]any{"name": "Cedar Loop", "km": 4}).
		Do().ExpectOK()
	api.Get("/trails/cedar").Do().ExpectOK().ExpectJSONPath("$.km", 4)
	api.Get("/docs").Do().ExpectStatus(404)
}
