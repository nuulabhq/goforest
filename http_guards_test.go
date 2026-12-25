package forest_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
)

func TestHeaderGuard(t *testing.T) {
	const credential = "Token test-value"
	for _, tc := range []struct {
		name   string
		values []string
		calls  int
		allow  bool
	}{
		{"missing", nil, 0, false},
		{"blank", []string{" \t"}, 0, false},
		{"duplicate", []string{credential, credential}, 0, false},
		{"mixed", []string{credential, "different"}, 0, false},
		{"invalid", []string{"Token secret-value"}, 1, false},
		{"verified", []string{credential}, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			for _, value := range tc.values {
				r.Header.Add("X-Token", value)
			}
			calls := 0
			guard := forest.HeaderGuard("x-token", func(value string) bool {
				calls++
				return value == credential
			})
			ctx := forest.NewCtx(httptest.NewRecorder(), r)
			ok, err := guard.CanActivate(ctx)
			if calls != tc.calls || ok != tc.allow || (err == nil) != tc.allow {
				t.Fatalf("calls=%d, ok=%t, err=%v", calls, ok, err)
			}
			if err != nil && (forest.AsHTTPError(err).Status != 401 || strings.Contains(err.Error(), "value")) {
				t.Fatalf("unexpected credential error: %v", err)
			}
			if _, set := auth.PrincipalFromCtx(ctx); set {
				t.Fatal("header verification created a principal")
			}
		})
	}
}

func TestTenantSession(t *testing.T) {
	type session struct {
		Org   string
		Admin bool
	}
	for _, tc := range []struct {
		name, path string
		headers    []string
		want       int
	}{
		{"missing", "west", nil, 401},
		{"blank", "west", []string{" \t"}, 401},
		{"duplicate", "west", []string{"Bearer viewer", "Bearer admin"}, 401},
		{"invalid", "east", []string{"Bearer secret-value"}, 401},
		{"missing path", "", []string{"Bearer viewer"}, 404},
		{"empty tenant", "", []string{"Bearer empty"}, 404},
		{"blank tenant", " ", []string{"Bearer blank"}, 404},
		{"wrong tenant", "east", []string{"Bearer viewer"}, 404},
		{"different case", "West", []string{"Bearer viewer"}, 404},
		{"valid", "west", []string{"Bearer viewer"}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.SetPathValue("org", tc.path)
			r.Header.Set("X-Tenant", tc.path)
			r.Header.Set("X-Role", "admin")
			for _, h := range tc.headers {
				r.Header.Add("Authorization", h)
			}
			lookup := func(h string) (session, bool) {
				if h == "Bearer empty" {
					return session{}, true
				}
				if h == "Bearer blank" {
					return session{Org: " "}, true
				}
				return session{Org: "west"}, h == "Bearer viewer"
			}
			got, err := forest.TenantSession(r, "org", lookup, func(s session) string { return s.Org })
			if tc.want == 200 {
				if err != nil || got != (session{Org: "west"}) {
					t.Fatalf("session=%+v, err=%v", got, err)
				}
			} else if err == nil || err.Status != tc.want || got != (session{}) || strings.Contains(err.Error(), "secret-value") {
				t.Fatalf("want %d with no session, got %+v, err=%+v", tc.want, got, err)
			}
		})
	}
}

func TestGuardNilInputs(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer viewer")
	r.SetPathValue("org", "west")
	ctx := forest.NewCtx(httptest.NewRecorder(), r)
	auth.SetPrincipal(ctx, nil)
	for _, guard := range []forest.Guard{forest.HeaderGuard("Authorization", nil), auth.TenantGuard("org", "org_id")} {
		for _, c := range []*forest.Ctx{nil, ctx} {
			if ok, err := guard.CanActivate(c); ok || err == nil || forest.AsHTTPError(err).Status != 401 {
				t.Fatalf("expected unauthorized, got ok=%t, err=%v", ok, err)
			}
		}
	}

	lookup := func(string) (*string, bool) { return nil, true }
	tenant := func(s *string) string { return *s }
	check := func(s *string, err *forest.HTTPError) {
		t.Helper()
		if s != nil || err == nil || err.Status != 401 {
			t.Fatalf("expected unauthorized, got session=%v, err=%v", s, err)
		}
	}
	check(forest.TenantSession(nil, "org", lookup, tenant))
	check(forest.TenantSession(r, "org", nil, tenant))
	check(forest.TenantSession(r, "org", lookup, nil))
	check(forest.TenantSession(r, "org", lookup, tenant))
}

func ExampleTenantSession() {
	type Session struct{ Org string }
	sessions := map[string]Session{"Bearer example": {Org: "west"}}
	lookup := func(header string) (Session, bool) {
		s, ok := sessions[header]
		return s, ok
	}
	r := httptest.NewRequest(http.MethodGet, "/orgs/west", nil)
	r.SetPathValue("org", "west")
	r.Header.Set("Authorization", "Bearer example")
	s, err := forest.TenantSession(r, "org", lookup, func(s Session) string { return s.Org })
	if err != nil {
		fmt.Println(err.Status)
		return
	}
	fmt.Println(s.Org)
	// Output: west
}
