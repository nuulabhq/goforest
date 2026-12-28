package services

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/api"
	"github.com/nuulabhq/goforest/storage"
	"github.com/redis/go-redis/v9"
)

type sampleProvider struct{}

func (sampleProvider) Begin(_ context.Context, d json.RawMessage) (any, []byte, error) {
	return map[string]string{"method": "test"}, []byte("server-owned-state"), nil
}
func (sampleProvider) Complete(_ context.Context, secret []byte, d json.RawMessage) (User, error) {
	if string(secret) != "server-owned-state" || string(d) != `"valid"` {
		return User{}, errors.New("incorrect provider response")
	}
	return User{ID: "account1", Roles: []string{"staff"}}, nil
}

func server(t *testing.T, o Options) (*Server, *forest.App) {
	t.Helper()
	if o.Password == nil {
		o.Password = func(_ context.Context, email, password string) (User, error) {
			if password != "example" {
				return User{}, errors.New("invalid")
			}
			return User{ID: email, Email: email, TenantID: "a", Roles: []string{"staff"}}, nil
		}
	}
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	app := forest.New(nil)
	if err := s.Register(app.Router()); err != nil {
		t.Fatal(err)
	}
	return s, app
}
func invoke(app *forest.App, method, path, auth, body string, offset ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	if len(offset) > 0 {
		req.Header.Set("Upload-Offset", offset[0])
	}
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	app.ServeHTTP(w, req)
	return w
}
func do(t *testing.T, app *forest.App, method, path, auth, body string, status int, offset ...string) string {
	t.Helper()
	w := invoke(app, method, path, auth, body, offset...)
	if method == "POST" && status == 200 && path != "/auth/anonymous" && !strings.HasSuffix(path, "/complete") || method == "POST" && status == 200 && strings.HasPrefix(path, "/auth/providers/") {
		status = 201
	}
	if w.Code != status {
		t.Fatalf("%s %s expected %d, got %d", method, path, status, w.Code)
	}
	return strings.TrimSpace(w.Body.String())
}
func read[T any](t *testing.T, response string) T {
	t.Helper()
	var out T
	if err := json.Unmarshal([]byte(response), &out); err != nil {
		t.Fatal(err)
	}
	return out
}
func login(t *testing.T, app *forest.App, email string) Session {
	t.Helper()
	return read[Session](t, do(t, app, "POST", "/auth/sign-in", "", fmt.Sprintf(`{"email":%q,"password":"example"}`, email), 200))
}
func TestSignIn(t *testing.T) {
	var magic, registration string
	_, app := server(t, Options{
		Providers: map[string]Provider{"example": sampleProvider{}},
		CheckFactor: func(ctx context.Context, user User, code string) error {
			if code != "ok" {
				return errors.New("wrong factor")
			}
			return nil
		},
		SendMagic: func(_ context.Context, email, link string) (User, error) { magic = link; return User{ID: email}, nil },
		Push:      func(_ context.Context, u User, id, platform, token string) error { registration = token; return nil },
	})
	do(t, app, "POST", "/auth/sign-in", "", `{"password":"example","email":"u"}`, 401)
	do(t, app, "POST", "/auth/sign-in", "", `{"password":"example","email":"u","roles":["root"]}`, 400)
	do(t, app, "POST", "/auth/sign-in", "", `{"password":"example","email":"u","factor":"ok"}`, 200)
	do(t, app, "POST", "/auth/magic", "", `{"email":"new"}`, 200)
	proof := fmt.Sprintf(`{"token":%q,"factor":"ok"}`, magic)
	do(t, app, "POST", "/auth/verify", "", proof, 200)
	do(t, app, "POST", "/auth/verify", "", proof, 401)
	begin := do(t, app, "POST", "/auth/providers/example/begin", "", `{"email":"other"}`, 200)
	if strings.Contains(begin, "server-owned-state") {
		t.Fatal("challenge leaked secret")
	}
	handle := read[struct {
		ID string `json:"id"`
	}](t, begin).ID
	result := fmt.Sprintf(`{"id":%q,"response":"valid","factor":"ok"}`, handle)
	sess := read[Session](t, do(t, app, "POST", "/auth/providers/example/complete", "", result, 200))
	if sess.User.ID != "account1" {
		t.Fatal("provider user mismatch")
	}
	do(t, app, "POST", "/auth/providers/example/complete", "", result, 401)
	do(t, app, "POST", "/auth/push", sess.AccessToken, `{"token":"push-token","platform":"android"}`, 200)
	if registration != "push-token" {
		t.Fatal("push registration failed")
	}
}
func TestSessionRotation(t *testing.T) {
	_, app := server(t, Options{Anonymous: true, Resolve: func(_ context.Context, u User, tenant string) (User, error) {
		if tenant != "a" && tenant != "b" {
			return User{}, errors.New("forbidden")
		}
		u.TenantID = tenant
		return u, nil
	}})
	sess := login(t, app, "one")
	other := login(t, app, "two")
	do(t, app, "POST", "/auth/anonymous", "", "{}", 200)
	d := read[[]struct {
		ID string `json:"id"`
	}](t, do(t, app, "GET", "/auth/devices", sess.AccessToken, "", 200))
	if len(d) != 1 || d[0].ID == "" {
		t.Fatal(d)
	}
	do(t, app, "DELETE", "/auth/devices/"+d[0].ID, other.AccessToken, "", 204)
	do(t, app, "GET", "/auth/user", sess.AccessToken, "", 200)
	req := fmt.Sprintf(`{"refresh_token":%q}`, sess.RefreshToken)
	next := read[Session](t, do(t, app, "POST", "/auth/refresh", "", req, 200))
	do(t, app, "GET", "/auth/user", sess.AccessToken, "", 401)
	do(t, app, "GET", "/auth/user", next.AccessToken, "", 200)
	do(t, app, "POST", "/auth/refresh", "", req, 401)
	do(t, app, "GET", "/auth/user", next.AccessToken, "", 401)
	do(t, app, "POST", "/auth/switch", "", fmt.Sprintf(`{"refresh_token":%q,"tenant_id":"forbidden"}`, other.RefreshToken), 401)
	switched := read[Session](t, do(t, app, "POST", "/auth/switch", "", fmt.Sprintf(`{"refresh_token":%q,"tenant_id":"b"}`, other.RefreshToken), 200))
	if switched.User.TenantID != "b" {
		t.Fatal("incorrect tenant")
	}
	do(t, app, "POST", "/auth/sign-out", "", fmt.Sprintf(`{"refresh_token":%q}`, switched.RefreshToken), 200)
	do(t, app, "GET", "/auth/user", switched.AccessToken, "", 401)
}
func TestConcurrentRotation(t *testing.T) {
	_, app := server(t, Options{})
	sess := login(t, app, "one")
	req := fmt.Sprintf(`{"refresh_token":%q}`, sess.RefreshToken)
	var wg sync.WaitGroup
	var successes atomic.Int64
	for range 12 {
		wg.Go(func() {
			if invoke(app, "POST", "/auth/refresh", "", req).Code == 201 {
				successes.Add(1)
			}
		})
	}
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatal("concurrent refresh", successes.Load())
	}
}
func TestDemoLogin(t *testing.T) {
	t.Setenv("FOREST_SDK_EMAIL", "demo@example.org")
	t.Setenv("FOREST_SDK_PASSWORD_HASH", "bad")
	t.Setenv("FOREST_PUBLIC_URL", "")
	t.Setenv("FOREST_STORAGE_DIR", "")
	t.Setenv("FOREST_SDK_ROLES", "reader,auditor")
	if _, err := FromEnv(blueprint.Document{}, api.Options{}); err == nil {
		t.Fatal("bad password digest")
	}
	hash, err := auth.HashPassword("example")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FOREST_SDK_PASSWORD_HASH", hash)
	s, err := FromEnv(blueprint.Document{}, api.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	app := forest.New(nil)
	s.Register(app.Router())
	sess := login(t, app, "demo@example.org")
	if !slices.Equal(sess.User.Roles, []string{"reader", "auditor"}) {
		t.Fatal("demo user roles")
	}
}
func TestFiles(t *testing.T) {
	_, app := server(t, Options{MaxUploadBytes: 2048, ValidateFile: func(_ context.Context, key, content string, v []byte) error {
		if string(v) == "bad" {
			return errors.New("invalid content")
		}
		return nil
	}})
	user := login(t, app, "u").AccessToken
	other := login(t, app, "v").AccessToken
	const key = "/storage/private/group/document"
	do(t, app, "PUT", key, user, "bad", 422)
	do(t, app, "PUT", key, user, strings.Repeat("x", 2049), 413)
	do(t, app, "PUT", key, user, "example", 200)
	do(t, app, "GET", key, other, "", 404)
	do(t, app, "GET", key, "", "", 401)
	do(t, app, "PUT", "/storage/private/../document", user, "x", 400)
	if got := do(t, app, "GET", "/storage/private?prefix=group/", user, "", 200); !strings.Contains(got, "group/document") {
		t.Fatal(got)
	}
	if got := do(t, app, "GET", "/storage/private", other, "", 200); got != "[]" {
		t.Fatal(got)
	}
	signed := read[map[string]string](t, do(t, app, "POST", "/storage/sign/private/group/document", user, `{"expires_in":60}`, 200))["url"]
	if got := do(t, app, "GET", signed, "", "", 200); got != "example" {
		t.Fatal(got)
	}
	do(t, app, "GET", signed+"x", "", "", 404)
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 5, 10))); err != nil {
		t.Fatal(err)
	}
	do(t, app, "PUT", key, user, img.String(), 200)
	res := invoke(app, "GET", key+"?width=4", user, "")
	out, err := jpeg.DecodeConfig(bytes.NewReader(res.Body.Bytes()))
	if err != nil || out.Width != 4 || out.Height != 8 {
		t.Fatal("bad image", err)
	}
	do(t, app, "DELETE", key, user, "", 204)
	do(t, app, "GET", key, user, "", 404)
}
func TestResumableUpload(t *testing.T) {
	_, app := server(t, Options{})
	user := login(t, app, "user").AccessToken
	other := login(t, app, "other").AccessToken
	start := read[uploadProgress](t, do(t, app, "POST", "/storage/uploads/bucket/key", user, `{"size":5,"content_type":"text/plain"}`, 200))
	path := "/storage/uploads/" + start.ID
	do(t, app, "PATCH", path, other, "a", 404, "0")
	do(t, app, "PATCH", path, user, "ab", 200, "0")
	do(t, app, "PATCH", path, user, "ab", 409, "0")
	do(t, app, "POST", path+"/complete", user, "{}", 409)
	res := read[uploadProgress](t, do(t, app, "GET", path, user, "", 200))
	if res.Offset != 2 {
		t.Fatal("offset", res)
	}
	do(t, app, "PATCH", path, user, "cde", 200, "2")
	do(t, app, "POST", path+"/complete", user, "{}", 200)
	if got := do(t, app, "GET", "/storage/bucket/key", user, "", 200); got != "abcde" {
		t.Fatal(got)
	}
	do(t, app, "GET", path, user, "", 404)
}

type signDisk struct{ storage.Disk }

func (signDisk) PresignedPutURL(key string, ttl time.Duration) (string, error) {
	return "https://example.invalid/" + key, nil
}
func TestDirectUploads(t *testing.T) {
	opt := Options{Disk: signDisk{storage.NewMemoryDisk()}, AllowDirectUpload: true}
	_, app := server(t, opt)
	user := login(t, app, "u").AccessToken
	const req = `{"method":"PUT"}`
	do(t, app, "POST", "/storage/sign/images/logo", user, req, 200)
	opt.ValidateFile = func(context.Context, string, string, []byte) error { return nil }
	_, app = server(t, opt)
	user = login(t, app, "u").AccessToken
	do(t, app, "POST", "/storage/sign/images/logo", user, req, 403)
}
func streamDoc(t *testing.T) blueprint.Document {
	d, err := blueprint.Decode([]byte(`models:
  Task:
    fields: {tenant_id: string, label: string}
    tenant: tenant_id
    policy: {read: [staff], fields: [id, label]}
`))
	if err != nil {
		t.Fatal(err)
	}
	return *d
}
func TestRealtime(t *testing.T) {
	callback := 0
	s, app := server(t, Options{Document: streamDoc(t), Hooks: api.Options{AfterCommit: func(context.Context, api.Event) { callback++ }}, AuthorizeChannel: func(_ context.Context, p api.Principal, c, action string) error {
		if c == "team" {
			return nil
		}
		return errors.New("forbidden")
	}})
	user := login(t, app, "u").AccessToken
	const endpoint = "/realtime/poll"
	initial := read[[]Event](t, do(t, app, "GET", endpoint, user, "", 200))[0]
	if initial.Event != "reset" {
		t.Fatal(initial)
	}
	do(t, app, "GET", endpoint+"?channel=secret", user, "", 403)
	for _, tenant := range []string{"a", "b"} {
		s.AfterCommit(t.Context(), api.Event{Model: "Task", Action: "create", ID: "sensitive", Principal: api.Principal{ID: "u", TenantID: tenant}})
	}
	if callback != 2 {
		t.Fatal(callback)
	}
	changed := read[[]Event](t, do(t, app, "GET", endpoint+"?since="+initial.ID, user, "", 200))
	if len(changed) != 1 || changed[0].Model != "Task" || changed[0].ID == "sensitive" {
		t.Fatal(changed)
	}
	do(t, app, "POST", "/realtime/send", user, `{"channel":"team","event":"typing","data":true}`, 200)
	frames := read[[]Event](t, do(t, app, "GET", endpoint+"?channel=team&since="+changed[0].ID, user, "", 200))
	if len(frames) != 1 || frames[0].Event != "typing" {
		t.Fatal(frames)
	}
	for range 300 {
		if err := s.Invalidate(t.Context(), "Task", "a", "refresh"); err != nil {
			t.Fatal(err)
		}
	}
	reset := read[[]Event](t, do(t, app, "GET", endpoint+"?since="+initial.ID, user, "", 200))
	if len(reset) != 1 || reset[0].Event != "reset" {
		t.Fatal(reset)
	}
}
func TestRedisInvalidation(t *testing.T) {
	dsn := os.Getenv("FOREST_TEST_REDIS_URL")
	if dsn == "" {
		t.Skip("use a disposable Redis server")
	}
	cfg, err := redis.ParseURL(dsn)
	if err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(cfg)
	t.Cleanup(func() { client.Close() })
	opts := Options{Document: streamDoc(t), Redis: client, RedisChannel: "forest-test-" + token()}
	a, _ := server(t, opts)
	_, app := server(t, opts)
	user := login(t, app, "u").AccessToken
	first := read[[]Event](t, do(t, app, "GET", "/realtime/poll", user, "", 200))[0]
	if err := a.Invalidate(t.Context(), "Task", "a", "create"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		events := read[[]Event](t, do(t, app, http.MethodGet, "/realtime/poll?since="+first.ID, user, "", 200))
		for _, e := range events {
			if e.Event == "invalidate" {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("invalidation did not reach other node")
}

func TestRegistrationHookAndMagicRevalidation(t *testing.T) {
	var link string
	u := User{ID: "alice", Email: "alice@example.test", TenantID: "a", Roles: []string{"manager"}}
	_, app := server(t, Options{
		RegisterRoutes: func(r *forest.Router, svc *Server) error {
			r.GET("/profile", func(c *forest.Ctx) error {
				user, err := svc.SessionUser(c)
				if err != nil {
					return err
				}
				return c.OK(user)
			})
			return nil
		},
		SendMagic: func(_ context.Context, email, token string) (User, error) { link = token; return u, nil },
		Resolve:   func(_ context.Context, _ User, _ string) (User, error) { return u, nil },
	})
	do(t, app, "GET", "/profile", "", "", 401)
	send := func() string {
		do(t, app, "POST", "/auth/magic", "", "{\"email\":\"alice@example.test\"}", 200)
		return fmt.Sprintf("{\"token\":%q}", link)
	}
	before := send()
	u.Roles = []string{"member"}
	session := read[Session](t, do(t, app, "POST", "/auth/verify", "", before, 200))
	got := read[User](t, do(t, app, "GET", "/profile", session.AccessToken, "", 200))
	if !slices.Equal(got.Roles, u.Roles) {
		t.Fatal("stale roles")
	}
	before = send()
	u.Email = "changed@example.test"
	do(t, app, "POST", "/auth/verify", "", before, 401)
}

func TestSignOutStopsStreamAndPendingRefresh(t *testing.T) {
	ready, release := make(chan struct{}), make(chan struct{})
	_, app := server(t, Options{Resolve: func(_ context.Context, u User, _ string) (User, error) {
		close(ready)
		<-release
		return u, nil
	}})
	sess := login(t, app, "alice")
	ts := httptest.NewServer(app)
	defer ts.Close()
	req, err := http.NewRequestWithContext(t.Context(), "GET", ts.URL+"/realtime", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+sess.AccessToken)
	client := ts.Client()
	client.Timeout = 3 * time.Second
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	// SSE flushes HTTP headers before revalidating the session. Wait for the
	// actual reset event so this tests revocation of an established stream.
	stream := bufio.NewReader(resp.Body)
	var initial Event
	for {
		line, err := stream.ReadString('\n')
		if err != nil {
			t.Fatal("waiting for initial event:", err)
		}
		if line == "\n" {
			break
		}
		if data, ok := strings.CutPrefix(line, "data: "); ok {
			if err := json.Unmarshal([]byte(data), &initial); err != nil {
				t.Fatal(err)
			}
		}
	}
	if initial.Event != "reset" {
		t.Fatalf("first event = %q, want reset", initial.Event)
	}
	body := fmt.Sprintf("{\"refresh_token\":%q}", sess.RefreshToken)
	result := make(chan int, 1)
	go func() { result <- invoke(app, "POST", "/auth/refresh", "", body).Code }()
	select {
	case <-ready:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("refresh failed to start")
	}
	do(t, app, "POST", "/auth/sign-out", "", body, 200)
	close(release)
	if status := <-result; status != 401 {
		t.Fatal("sign out raced refresh", status)
	}
	events, err := io.ReadAll(stream)
	if err != nil || len(events) != 0 {
		t.Fatalf("expected stream to close without further events, got %d bytes, err=%v", len(events), err)
	}
	do(t, app, "GET", "/auth/user", sess.AccessToken, "", 401)
}
