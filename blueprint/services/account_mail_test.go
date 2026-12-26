package services

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/mail"
)

func TestAccountMailRetryAndSupersession(t *testing.T) {
	ctx := t.Context()
	a, b := sqlSessionReplicas(t, "sqlite")
	store := NewMemorySessionStore()
	attempts := make(chan string, 8)
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg struct {
			Text string
			To   []string
		}
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil || len(msg.To) != 1 || !strings.Contains(msg.To[0], "ada@example.org") || r.Header.Get("Authorization") != "Bearer re_test_only" {
			t.Error("incorrect verification message or provider authorization")
			w.WriteHeader(400)
			return
		}
		attempts <- msg.Text
		if len(attempts) == 1 {
			http.Error(w, "sensitive provider response", 503)
			return
		}
		fmt.Fprintln(w, `{"id":"accepted"}`)
	}))
	defer relay.Close()
	sender := mail.New(mail.NewResendDriver("re_test_only", relay.URL), "no-reply@example.org")
	oldKey := bytes.Repeat([]byte{1}, 32)
	freshKey := bytes.Repeat([]byte{2}, 32)
	queue := func(db *SQLSessionStore, k []byte, previous ...[]byte) *AccountMail {
		cipher, err := auth.NewCipher(k, previous...)
		if err != nil {
			t.Fatal(err)
		}
		q, err := NewAccountMail(db.db, db.dialect, db.namespace, store, cipher, sender, "Shop")
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	first, second := queue(a, oldKey), queue(b, freshKey, oldKey)
	if err := first.AutoMigrate(ctx); err != nil {
		t.Fatal(err)
	}
	accounts, err := NewSQLAccounts(a.db, "sqlite", first.Enqueue)
	if err != nil {
		t.Fatal(err)
	}
	if err = accounts.AutoMigrate(ctx); err != nil {
		t.Fatal(err)
	}
	opts := Options{Sessions: store}
	if err = accounts.ConfigureServices(&opts); err != nil {
		t.Fatal(err)
	}
	_, app := server(t, opts)
	const signup = `{"email":"ada@example.org","password":"testing the first password"}`
	do(t, app, "POST", "/auth/sign-up", "", signup, 200)
	do(t, app, "POST", "/auth/sign-up", "", strings.Replace(signup, "first", "second", 1), 200)

	// The new worker can read messages written with the previous key. Only the
	// second signup should reach the provider, including after a transport error.
	failures := 0
	for range 8 {
		if _, err := a.db.Exec("UPDATE forest_sdk_mail SET due_at=0"); err != nil {
			t.Fatal(err)
		}
		claimed, err := second.DeliverOne(ctx)
		if !claimed && err == nil {
			break
		}
		if err != nil {
			if strings.Contains(err.Error(), "sensitive") {
				t.Fatal("provider body leaked")
			}
			failures++
		}
	}
	if len(attempts) != 2 || failures != 1 {
		t.Fatalf("got %d requests and %d failures", len(attempts), failures)
	}
	sent := <-attempts
	parts := strings.Split(sent, "\n\n")
	if sent != <-attempts || len(parts) != 3 {
		t.Fatal("retry changed the message")
	}
	verify := fmt.Sprintf(`{"token":%q}`, parts[1])
	do(t, app, "POST", "/auth/verify-email", "", verify, 200)
	do(t, app, "POST", "/auth/verify-email", "", verify, 400)

	do(t, app, "POST", "/auth/forgot-password", "", `{"email":"ada@example.org"}`, 200)
	if _, err := a.db.Exec("UPDATE forest_sdk_mail SET due_at=0,expires_at=0"); err != nil {
		t.Fatal(err)
	}
	if ok, err := second.DeliverOne(ctx); err != nil || !ok || len(attempts) != 0 {
		t.Fatal("expired email sent or not removed", err)
	}
	if ok, err := second.DeliverOne(ctx); err != nil || ok {
		t.Fatal("delivery queue did not drain", err)
	}
}
