package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestQuotes(t *testing.T) {
	app := newApp("test-key")
	defer app.Close(t.Context())

	for _, tc := range []struct {
		key, body string
		want      int
	}{
		{"", "{", 401}, // Guards run before decoding.
		{"wrong", `{"pages":3}`, 401},
		{"test-key", "", 400},
		{"test-key", "null", 400},
		{"test-key", "{", 400},
		{"test-key", `{"pages":3} {}`, 400},
		{"test-key", `{"pages":0}`, 400},
		{"test-key", `{"pages":3}`, 201},
	} {
		req := httptest.NewRequest("POST", "/quotes", strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		if tc.key != "" {
			req.Header.Set("X-Print-Key", tc.key)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("body %q: got %d %s, want %d", tc.body, rec.Code, rec.Body, tc.want)
		}
		if rec.Code == 201 {
			var quote Quote
			if err := json.Unmarshal(rec.Body.Bytes(), &quote); err != nil || quote.Cents != 24 {
				t.Fatalf("unexpected quote: %s", rec.Body)
			}
		}
	}
}
