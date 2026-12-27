package session_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint/services"
	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/session"
	"github.com/redis/go-redis/v9"
)

type browserAction func(*forest.Ctx, *session.Session[string]) error

// Run a real middleware pipeline so exception filters and writer wrappers are exercised too.
func visit(t *testing.T, mgr *session.Manager[string], cookie *http.Cookie, code int, action browserAction) *httptest.ResponseRecorder {
	t.Helper()
	app := forest.New(nil).Use(mgr.Middleware())
	defer app.Close(t.Context())
	app.Router().GET("/", func(c *forest.Ctx) error {
		s, ok := mgr.FromCtx(c)
		if !ok {
			t.Fatal("missing session")
		}
		return action(c, s)
	})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	app.ServeHTTP(w, req)
	if w.Code != code {
		t.Fatalf("got %d, want %d: %s", w.Code, code, w.Body.String())
	}
	return w
}

func onlyCookie(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Value == "" {
		t.Fatalf("expected a single live cookie: %v", cookies)
	}
	return cookies[0]
}
func startSession(t *testing.T, mgr *session.Manager[string]) *http.Cookie {
	return onlyCookie(t, visit(t, mgr, nil, 200, func(ctx *forest.Ctx, s *session.Session[string]) error {
		s.Set("first")
		return ctx.OK(s.Data())
	}))
}

func manager(t *testing.T, store session.Store) *session.Manager[string] {
	t.Helper()
	m, err := session.New[string](session.Config{Store: store, Sliding: true, Secret: "session-test-application-secret"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// Interleave requests at a deterministic point: both have already loaded the
// same snapshot, but the second commits before the first gets to save.
func checkConflictingSessions(t *testing.T, first, second session.Store) {
	t.Helper()
	a, b := manager(t, first), manager(t, second)
	for _, op := range []string{"revoke", "rotate", "update", "revokeID"} {
		cookie := startSession(t, a)
		old := visit(t, a, cookie, 409, func(ctx *forest.Ctx, stale *session.Session[string]) error {
			if stale.Data() != "first" {
				t.Fatal("missing initial value")
			}
			if op == "revokeID" {
				if err := b.RevokeID(t.Context(), cookie.Value); err != nil {
					t.Fatal(err)
				}
			} else {
				w := visit(t, b, cookie, 204, func(c *forest.Ctx, fresh *session.Session[string]) error {
					if fresh.Data() != "first" {
						t.Fatal("second manager did not load the same snapshot")
					}
					switch op {
					case "revoke":
						fresh.Revoke()
					case "rotate":
						fresh.Rotate()
					case "update":
						fresh.Set("second")
					}
					return c.NoContent()
				})
				if op == "rotate" {
					id := onlyCookie(t, w).Value
					if id == cookie.Value {
						t.Fatal("rotation reused the old ID")
					}
					if err := b.RevokeID(t.Context(), id); err != nil {
						t.Fatal(err)
					}
				}
			}
			// A sliding read alone used to undo a concurrent logout.
			if op != "revoke" {
				stale.Set("stale")
			}
			return ctx.OK("should not reach the client")
		})
		if strings.Contains(old.Body.String(), "should not") || len(old.Result().Cookies()) != 0 {
			t.Fatalf("%s: stale response escaped", op)
		}
		visit(t, b, cookie, 204, func(ctx *forest.Ctx, s *session.Session[string]) error {
			data, active := s.Get()
			if active != (op == "update") || (active && data != "second") {
				t.Fatalf("%s: state %q, active %t", op, data, active)
			}
			s.Revoke()
			return ctx.NoContent()
		})
	}
}

func TestBrowserSessionConflicts(t *testing.T) {
	local := cache.NewMemory()
	checkConflictingSessions(t, session.FromCacheStore(local), session.FromCacheStore(local))
	path := filepath.Join(t.TempDir(), "sessions.db")
	open := func() session.Store {
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		store, err := services.NewSQLSessionStore(db, "sqlite", "browser")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.AutoMigrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		return session.FromCASStore(store)
	}
	checkConflictingSessions(t, open(), open())
}

func TestRedisBrowserSessionConflicts(t *testing.T) {
	url := os.Getenv("FOREST_TEST_REDIS_URL")
	if url == "" {
		t.Skip("set FOREST_TEST_REDIS_URL to test Redis sessions")
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	ns := "web-" + rand.Text()
	open := func() session.Store {
		client := redis.NewClient(opts)
		t.Cleanup(func() { client.Close() })
		store, err := services.NewRedisSessionStore(client, ns)
		if err != nil {
			t.Fatal(err)
		}
		return session.FromCASStore(store)
	}
	checkConflictingSessions(t, open(), open())
}

type failingStore struct {
	session.Store
	fail   string
	writes int
}

var errStore = errors.New("test storage unavailable")

func (s *failingStore) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if s.fail == "get" {
		return nil, false, errStore
	}
	return s.Store.Get(ctx, key)
}
func (s *failingStore) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if s.fail == "set" {
		return errStore
	}
	s.writes++
	return s.Store.Set(ctx, key, value, ttl)
}
func (s *failingStore) Delete(ctx context.Context, key string) error {
	if s.fail == "delete" {
		return errStore
	}
	return s.Store.Delete(ctx, key)
}

func TestBrowserSessionFailures(t *testing.T) {
	store := &failingStore{Store: session.NewMemoryStore()}
	m := manager(t, store)
	ck := startSession(t, m)
	store.fail = "delete"
	failedLogout := visit(t, m, ck, 503, func(c *forest.Ctx, s *session.Session[string]) error {
		s.Revoke()
		err := c.NoContent()
		if c.StatusCode() != 503 {
			t.Errorf("reported status = %d, want 503", c.StatusCode())
		}
		return err
	})
	if len(failedLogout.Result().Cookies()) != 0 || !strings.Contains(failedLogout.Body.String(), "service_unavailable") {
		t.Fatal("failed logout did not preserve the cookie and report the error")
	}
	for _, failure := range []string{"get", "delete", "set"} {
		store.fail = failure
		w := visit(t, m, ck, 503, func(c *forest.Ctx, s *session.Session[string]) error {
			switch failure {
			case "get":
				t.Fatal("handler ran despite failed load")
			case "delete":
				s.Rotate()
			case "set":
				s.Set("change")
			}
			return c.OK("success")
		})
		if len(w.Result().Cookies()) != 0 || strings.Contains(w.Body.String(), "success") || store.writes != 1 {
			t.Fatalf("%s failure reported success or changed identity", failure)
		}
	}
	store.fail = ""
	visit(t, m, ck, 400, func(c *forest.Ctx, s *session.Session[string]) error {
		s.Set("discard this")
		return forest.BadRequest("handler rejected input")
	})
	if store.writes != 1 {
		t.Fatal("error filter stored rejected input")
	}
	w := visit(t, m, ck, 200, func(c *forest.Ctx, s *session.Session[string]) error {
		if s.Data() != "first" {
			t.Fatal("lost original state")
		}
		s.Set("retry")
		store.fail = "set"
		if !errors.Is(s.Save(), errStore) {
			t.Fatal("missing explicit save failure")
		}
		store.fail = ""
		if err := s.Save(); err != nil {
			t.Fatal(err)
		}
		return c.OK("saved")
	})
	if onlyCookie(t, w).Value != ck.Value || store.writes != 2 {
		t.Fatalf("unexpected duplicate commit: %d writes", store.writes)
	}
	store.fail = "set"
	visit(t, m, ck, 503, func(c *forest.Ctx, s *session.Session[string]) error {
		s.Rotate()
		return c.NoContent()
	})
	store.fail = ""
	visit(t, m, ck, 204, func(c *forest.Ctx, s *session.Session[string]) error {
		if _, ok := s.Get(); ok {
			t.Fatal("old cookie survived failed replacement")
		}
		return c.NoContent()
	})
}

func TestBrowserSessionCommitBoundary(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	m, err := session.New[string](session.Config{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	anon := visit(t, m, nil, 204, func(c *forest.Ctx, s *session.Session[string]) error { return c.NoContent() })
	if !strings.Contains(anon.Result().Header.Get("Vary"), "Cookie") {
		t.Fatal("anonymous response missing Vary")
	}
	ck := startSession(t, m)
	now = now.Add(time.Minute)
	w := visit(t, m, ck, 200, func(c *forest.Ctx, s *session.Session[string]) error {
		s.Revoke()
		s.Update(func(d *string) { *d = "different browser session" })
		c.Response().(http.Flusher).Flush()
		if !errors.Is(s.Save(), session.ErrResponseStarted) {
			t.Fatal("late Save succeeded")
		}
		return nil
	})
	rotated := onlyCookie(t, w)
	if rotated.Value == ck.Value {
		t.Fatal("revoked ID reused")
	}
	visit(t, m, rotated, 204, func(c *forest.Ctx, s *session.Session[string]) error {
		if s.Data() != "different browser session" || !s.CreatedAt().Equal(now) || !s.MaxExpiry().Equal(now.Add(24*time.Hour)) {
			t.Fatal("session lifetime was not reset")
		}
		return c.NoContent()
	})
	visit(t, m, ck, 204, func(c *forest.Ctx, s *session.Session[string]) error {
		if _, ok := s.Get(); ok {
			t.Fatal("revoked cookie still valid")
		}
		return c.NoContent()
	})
}
