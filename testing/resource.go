package foresttest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// ResourceCase describes an HTTP request and its expected response.
// Body is raw JSON by default, so malformed input can also be tested.
type ResourceCase struct {
	Method   string
	Path     string
	Headers  map[string]string
	Body     string
	Status   int
	Contains string // Optional response substring.
}

// TestResource executes cases in order against the same in-process handler.
// Use it for sequences such as create, retrieve, delete and confirm absence.
func TestResource(t testing.TB, handler http.Handler, cases ...ResourceCase) {
	t.Helper()
	if len(cases) == 0 {
		t.Fatal("foresttest: expected at least one resource case")
	}
	for i, tc := range cases {
		req := httptest.NewRequestWithContext(t.Context(), tc.Method, tc.Path, strings.NewReader(tc.Body))
		if tc.Body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range tc.Headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.Status {
			t.Errorf("case %d %s %s: expected %d, got %d; body: %s", i+1, req.Method, tc.Path, tc.Status, rec.Code, rec.Body)
		} else if tc.Contains != "" && !strings.Contains(rec.Body.String(), tc.Contains) {
			t.Errorf("case %d %s %s: response missing %q; body: %s", i+1, req.Method, tc.Path, tc.Contains, rec.Body)
		}
	}
}
