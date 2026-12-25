package idempotency_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/idempotency"
)

func TestScopedIdempotency(t *testing.T) {
	app := forest.New(nil)
	svc := idempotency.NewService(idempotency.Config{})
	var calls atomic.Int32
	scope := func(c *forest.Ctx) string {
		switch c.Header("Authorization") {
		case "Bearer first":
			return "west/one"
		case "Bearer second":
			return "west/two"
		}
		return ""
	}
	handler := func(c *forest.Ctx) error {
		body, err := io.ReadAll(c.Request().Body)
		if err != nil {
			return err
		}
		c.SetHeader("Set-Cookie", "test=1")
		c.SetHeader("X-Credential", "sensitive")
		c.SetHeader("ETag", `"1"`)
		return c.Created(fmt.Sprintf("%s-%d", body, calls.Add(1)))
	}
	app.Router().POST("/orders", handler).Interceptors(forest.Idempotent(svc, scope))
	invoke := func(auth, path, body string, status int, keys ...string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", auth)
		for _, key := range keys {
			req.Header.Add("Idempotency-Key", key)
		}
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("expected %d, got %d for %s: %s", status, rec.Code, path, rec.Body)
		}
		return rec
	}
	invoke("Bearer first", "/orders", "one", 400)
	invoke("Bearer first", "/orders", "one", 400, " ")
	invoke("Bearer first", "/orders", "one", 400, "k", "k")
	invoke("Bearer first", "/orders", "one", 400, strings.Repeat("k", 257))
	invoke("", "/orders", "one", 401, "k")
	invoke("Bearer first", "/orders", strings.Repeat("x", 1<<20+1), 413, "k")
	first := invoke("Bearer first", "/orders", "one", 201, "k")
	second := invoke("Bearer second", "/orders", "one", 201, "k")
	if !strings.Contains(first.Body.String(), "one-1") || !strings.Contains(second.Body.String(), "one-2") {
		t.Fatalf("receipt isolation or body restoration failed: %s %s", first.Body, second.Body)
	}
	retry := invoke("Bearer first", "/orders", "one", 201, "k")
	if !bytes.Equal(first.Body.Bytes(), retry.Body.Bytes()) || retry.Header().Get("Idempotent-Replayed") != "true" || retry.Header().Get("ETag") != `"1"` || retry.Header().Get("Set-Cookie") != "" || retry.Header().Get("X-Credential") != "" {
		t.Fatalf("unexpected replay %v %s", retry.Header(), retry.Body)
	}
	invoke("Bearer first", "/orders", "two", 422, "k")
	invoke("Bearer first", "/orders?currency=EUR", "one", 422, "k")
	if calls.Load() != 2 {
		t.Fatalf("unexpected executions: %d", calls.Load())
	}
}

func TestScopedIdempotencyChecksBeforeReplay(t *testing.T) {
	app := forest.New(nil)
	svc := idempotency.NewService(idempotency.Config{})
	allowed := true
	calls := 0
	app.Router().POST("/orders", forest.StrictJSON(func(c *forest.Ctx, s string) (string, error) {
		calls++
		return s, nil
	})).Guards(forest.GuardFunc(func(_ *forest.Ctx) (bool, error) { return allowed, nil })).
		Interceptors(forest.Idempotent(svc, func(*forest.Ctx) string { return "tenant/actor" })).
		Use(forest.BodyLimit(4))
	for i, tc := range []struct {
		body   string
		status int
	}{{`"ok"x`, 413}, {`"ok"`, 201}, {`"ok"`, 201}, {`"ok"`, 403}} {
		if i == 3 {
			allowed = false
		}
		req := httptest.NewRequest(http.MethodPost, "/orders", strings.NewReader(tc.body))
		req.Header.Set("Idempotency-Key", "same")
		rec := httptest.NewRecorder()
		app.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Fatalf("case %d expected %d, got %d: %s", i, tc.status, rec.Code, rec.Body)
		}
	}
	if calls != 1 {
		t.Fatalf("handler ran %d times", calls)
	}
}
