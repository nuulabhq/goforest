package forest

import (
	"net/http"
	"reflect"
	"strings"
)

// HeaderGuard requires exactly one nonblank header value accepted by verify.
// The verifier receives the full value, including any authentication scheme.
// This guard leaves the current principal unchanged.
func HeaderGuard(name string, verify func(string) bool) Guard {
	return GuardFunc(func(ctx *Ctx) (bool, error) {
		if ctx != nil && verify != nil {
			if value := singleHeader(ctx.Request(), name); value != "" && verify(value) {
				return true, nil
			}
		}
		return false, Unauthorized("invalid credentials")
	})
}

func singleHeader(r *http.Request, name string) string {
	if r == nil || strings.TrimSpace(name) == "" {
		return ""
	}
	values := r.Header.Values(name)
	if len(values) != 1 || strings.TrimSpace(values[0]) == "" {
		return ""
	}
	return values[0]
}

func matchesTenant(param, path, tenant string) bool {
	return strings.TrimSpace(param) != "" && strings.TrimSpace(tenant) != "" && tenant == path
}

// TenantSession authenticates a net/http request with lookup, passing the
// complete Authorization header. It returns 401 for invalid credentials and
// 404 unless tenant(session) exactly matches the nonblank r.PathValue(param).
// On failure the session is the zero value. The handler remains responsible
// for resource ownership and action permissions.
func TenantSession[T any](r *http.Request, param string, lookup func(string) (T, bool), tenant func(T) string) (T, *HTTPError) {
	var zero T
	header := singleHeader(r, "Authorization")
	if header == "" || lookup == nil || tenant == nil {
		return zero, Unauthorized("invalid credentials")
	}
	session, ok := lookup(header)
	if !ok || isNilValue(session) {
		return zero, Unauthorized("invalid credentials")
	}
	if !matchesTenant(param, r.PathValue(param), tenant(session)) {
		return zero, NotFound("not found")
	}
	return session, nil
}

// An interface can hold a typed nil even when the interface itself is not nil.
func isNilValue(value any) bool {
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}
