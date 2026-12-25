package main

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"testing"
)

func TestTrails(t *testing.T) {
	app := newApp()
	if err := app.Bootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer app.Close(t.Context())

	get := func(path string, dst any) {
		t.Helper()
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), dst) != nil {
			t.Fatalf("GET %s returned %d %s", path, rec.Code, rec.Body)
		}
	}
	var list TrailList
	get("/api/trails", &list)
	if !slices.Equal(list.Names, []string{"Fern", "Pine"}) {
		t.Fatal(list.Names)
	}
	var spec struct {
		Paths map[string]map[string]json.RawMessage
	}
	get("/openapi.json", &spec)
	if spec.Paths["/api/trails"]["get"] == nil {
		t.Fatal("missing operation in OpenAPI")
	}
}
