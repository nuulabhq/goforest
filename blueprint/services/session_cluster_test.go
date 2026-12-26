package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/blueprint/api"
	"github.com/nuulabhq/goforest/mail"
)

func TestSharedAuthLifecycle(t *testing.T) {
	for _, backend := range []string{"sqlite", "redis", "postgres", "mysql"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			dialect := backend
			if dialect == "redis" {
				dialect = "sqlite"
			}
			a, b := sqlSessionReplicas(t, dialect)
			var first, second SessionStore = a, b
			if backend == "redis" {
				ns := "auth." + token()
				first, _ = redisSessionTestStore(t, ns)
				second, _ = redisSessionTestStore(t, ns)
			} else if err := a.AutoMigrate(ctx); err != nil {
				t.Fatal(err)
			}
			inbox := mail.NewFakeDriver()
			secret, err := auth.NewCipherFromSecret(token())
			if err != nil {
				t.Fatal(err)
			}
			replica := func(db *SQLSessionStore, store SessionStore, migrate bool) (*Server, *forest.App, *AccountMail) {
				outbox, err := NewAccountMail(db.db, dialect, db.namespace, store, secret, mail.New(inbox, "sender@example.org"), "Shop")
				if err != nil {
					t.Fatal(err)
				}
				directory, err := NewSQLAccounts(db.db, dialect, outbox.Enqueue)
				if err != nil {
					t.Fatal(err)
				}
				if migrate {
					if err := directory.AutoMigrate(ctx); err != nil {
						t.Fatal(err)
					}
					if err := outbox.AutoMigrate(ctx); err != nil {
						t.Fatal(err)
					}
				}
				opts := Options{Sessions: store, Providers: map[string]Provider{"work": sampleProvider{}}}
				if err := directory.ConfigureServices(&opts); err != nil {
					t.Fatal(err)
				}
				s, app := server(t, opts)
				return s, app, outbox
			}
			left, x, q1 := replica(a, first, true)
			_, y, q2 := replica(b, second, false)
			const email = "test@example.org"
			const signup = `{"email":"test@example.org","password":"a long testing password"}`
			const request = `{"email":"test@example.org"}`
			send := func(subject string) string {
				t.Helper()
				var payload []byte
				if err := a.db.QueryRow("SELECT payload FROM forest_sdk_mail").Scan(&payload); err != nil {
					t.Fatal(err)
				}
				if bytes.Contains(payload, []byte(email)) {
					t.Fatal("plaintext recipient")
				}
				if _, err := a.db.Exec("UPDATE forest_sdk_mail SET due_at=0"); err != nil {
					t.Fatal(err)
				}
				var wg sync.WaitGroup
				for _, q := range []*AccountMail{q1, q2} {
					wg.Go(func() {
						if _, err := q.DeliverOne(ctx); err != nil {
							t.Error(err)
						}
					})
				}
				wg.Wait()
				sent := inbox.Sent()
				if len(sent) != 1 || !inbox.HasSentTo(email, subject) {
					t.Fatal("expected exactly one", subject)
				}
				code := strings.Split(sent[0].Text, "\n\n")[1]
				if bytes.Contains(payload, []byte(code)) || !strings.Contains(sent[0].HTML, code) {
					t.Fatal("incorrect code handling")
				}
				inbox.Reset()
				return code
			}
			do(t, x, "POST", "/auth/sign-up", "", signup, 200)
			verify := fmt.Sprintf(`{"token":%q}`, send("Verify"))
			do(t, y, "POST", "/auth/verify-email", "", verify, 200)
			do(t, x, "POST", "/auth/verify-email", "", verify, 400)
			session := read[Session](t, do(t, x, "POST", "/auth/sign-in", "", signup, 200))
			do(t, y, "GET", "/auth/user", session.AccessToken, "", 200)
			state, err := second.Get(ctx, accountKey(session.User.ID))
			if err != nil || len(state) == 0 || bytes.Contains(state, []byte(session.AccessToken)) || bytes.Contains(state, []byte(session.RefreshToken)) {
				t.Fatal("unexpected account storage")
			}
			left.Close()
			_, x, q1 = replica(a, first, false)
			do(t, x, "GET", "/auth/user", session.AccessToken, "", 200)
			refresh := func(s Session) string { return fmt.Sprintf(`{"refresh_token":%q}`, s.RefreshToken) }
			rotated := read[Session](t, do(t, y, "POST", "/auth/refresh", "", refresh(session), 200))
			do(t, x, "GET", "/auth/user", session.AccessToken, "", 401)
			do(t, x, "GET", "/auth/user", rotated.AccessToken, "", 200)
			do(t, x, "POST", "/auth/refresh", "", refresh(session), 401)
			do(t, y, "GET", "/auth/user", rotated.AccessToken, "", 401)

			do(t, x, "POST", "/auth/magic", "", request, 200)
			magic := fmt.Sprintf(`{"token":%q}`, send("Sign in"))
			one := read[Session](t, do(t, y, "POST", "/auth/verify", "", magic, 200))
			do(t, x, "POST", "/auth/verify", "", magic, 401)
			two := read[Session](t, do(t, x, "POST", "/auth/sign-in", "", signup, 200))
			devices := read[[]struct {
				ID      string
				Current bool
			}](t, do(t, y, "GET", "/auth/devices", one.AccessToken, "", 200))
			if len(devices) != 2 {
				t.Fatal("device list did not converge")
			}
			for _, d := range devices {
				if !d.Current {
					do(t, y, "DELETE", "/auth/devices/"+d.ID, one.AccessToken, "", 204)
				}
			}
			do(t, x, "GET", "/auth/user", two.AccessToken, "", 401)
			two = read[Session](t, do(t, x, "POST", "/auth/sign-in", "", signup, 200))
			do(t, x, "POST", "/auth/magic", "", request, 200)
			pending := fmt.Sprintf(`{"token":%q}`, send("Sign in"))
			do(t, y, "POST", "/auth/forgot-password", "", request, 200)
			reset := fmt.Sprintf(`{"token":%q,"password":"another long testing password"}`, send("Reset"))
			do(t, x, "POST", "/auth/reset-password", "", reset, 200)
			do(t, y, "POST", "/auth/verify", "", pending, 401)
			do(t, y, "GET", "/auth/user", one.AccessToken, "", 401)
			do(t, y, "POST", "/auth/refresh", "", refresh(two), 401)
			do(t, x, "POST", "/auth/sign-in", "", signup, 401)
			change := strings.Replace(signup, "a long", "another long", 1)
			sess := read[Session](t, do(t, y, "POST", "/auth/sign-in", "", change, 200))
			var wins atomic.Int64
			var wg sync.WaitGroup
			for _, app := range []*forest.App{x, y} {
				wg.Go(func() {
					code := invoke(app, "POST", "/auth/refresh", "", refresh(sess)).Code
					if code == 201 {
						wins.Add(1)
					} else if code != 401 {
						t.Errorf("unexpected response %d", code)
					}
				})
			}
			wg.Wait()
			if wins.Load() != 1 {
				t.Fatalf("accepted %d competing refreshes", wins.Load())
			}
			// A challenge begun on one process can be completed on the other exactly once.
			begin := read[struct{ ID string }](t, do(t, x, "POST", "/auth/providers/work/begin", "", "{}", 200))
			response := fmt.Sprintf(`{"id":%q,"response":"valid"}`, begin.ID)
			do(t, y, "POST", "/auth/providers/work/complete", "", response, 200)
			do(t, x, "POST", "/auth/providers/work/complete", "", response, 401)
		})
	}
}

type failingStore struct {
	SessionStore
	down atomic.Bool
}

func (f *failingStore) Get(ctx context.Context, k string) ([]byte, error) {
	if f.down.Load() {
		return nil, errors.New("private connection details")
	}
	return f.SessionStore.Get(ctx, k)
}
func TestSessionFailureDoesNotDelegate(t *testing.T) {
	store := &failingStore{SessionStore: NewMemorySessionStore()}
	_, app := server(t, Options{Sessions: store, Hooks: api.Options{Authenticate: func(*forest.Ctx) (api.Principal, error) { return api.Principal{ID: "fallback"}, nil }}})
	sess := login(t, app, "one")
	do(t, app, "GET", "/auth/user", "fs_invalid", "", 401)
	store.down.Store(true)
	out := do(t, app, "GET", "/auth/user", sess.AccessToken, "", 503)
	if strings.Contains(out, "private") {
		t.Fatal("session store errors disclosed")
	}
	store.down.Store(false)
	do(t, app, "GET", "/auth/user", sess.AccessToken, "", 200)
}

func TestSessionSharedRateBudget(t *testing.T) {
	shared := NewMemorySessionStore()
	_, x := server(t, Options{Sessions: shared})
	_, y := server(t, Options{Sessions: shared})
	for range 15 {
		do(t, x, "GET", "/auth/user", "", "", 401)
		do(t, y, "GET", "/auth/user", "", "", 401)
	}
	do(t, x, "GET", "/auth/user", "", "", 429)
}

func TestChallengeIsEncryptedAndSingleUse(t *testing.T) {
	store := NewMemorySessionStore()
	key := token()
	ctx := t.Context()
	const private = "opaque login provider verifier"
	if err := PutChallenge(ctx, store, "example", key, []byte(private), time.Minute); err != nil {
		t.Fatal(err)
	}
	raw, _ := store.Get(ctx, "once:"+fingerprint("example\x00"+key))
	if len(raw) == 0 || bytes.Contains(raw, []byte(private)) {
		t.Fatal("plaintext challenge")
	}
	if wrong, err := TakeChallenge(ctx, store, "other", key); wrong != nil || err != nil {
		t.Fatal("challenge purpose mismatch")
	}
	var success atomic.Int64
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			data, err := TakeChallenge(ctx, store, "example", key)
			if err != nil {
				t.Error(err)
			}
			if string(data) == private {
				success.Add(1)
			}
		})
	}
	wg.Wait()
	if success.Load() != 1 {
		t.Fatal("challenge reuse")
	}
}
