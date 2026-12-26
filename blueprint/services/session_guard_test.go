package services

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestResetInterruptsOnlyMatchingLogin(t *testing.T) {
	for _, same := range []bool{true, false} {
		t.Run(fmt.Sprintf("same_account_%t", same), func(t *testing.T) {
			store := NewMemorySessionStore()
			u := User{ID: "alice", Email: "alice@example.org"}
			if !same {
				u = User{ID: "bob", Email: "bob@example.org"}
			}
			d := &directory{user: u, verified: true}
			_, b := server(t, Options{Sessions: store, Accounts: d})
			// Complete a reset through another server after password verification
			// but before the login is allowed to publish a new session.
			_, a := server(t, Options{Sessions: store, Password: func(_ context.Context, email, _ string) (User, error) {
				do(t, b, "POST", "/auth/forgot-password", "", fmt.Sprintf(`{"email":%q}`, u.Email), 200)
				do(t, b, "POST", "/auth/reset-password", "", fmt.Sprintf(`{"token":%q,"password":"another long testing password"}`, d.recovery), 200)
				return User{ID: "alice", Email: email}, nil
			}})
			status := 200
			if same {
				status = 401
			}
			do(t, a, "POST", "/auth/sign-in", "", `{"email":"alice@EXAMPLE.ORG","password":"example"}`, status)
		})
	}
}

func TestAccountGenerationCoversNewChallenge(t *testing.T) {
	store := NewMemorySessionStore().(*memorySessions)
	d := &directory{user: User{ID: "account", Email: "test@example.org"}, verified: true}
	_, app := server(t, Options{Sessions: store, Accounts: d})
	k := accountKey("account")
	if ok, err := store.CompareAndSwap(t.Context(), k, nil, []byte(`{"Generation":"current","Devices":{}}`), time.Minute); err != nil || !ok {
		t.Fatal(err)
	}
	do(t, app, "POST", "/auth/forgot-password", "", `{"email":"test@example.org"}`, 200)
	if time.Until(store.records[k].until) < 5*time.Minute {
		t.Fatal("fresh code outlived the generation used to verify it")
	}
}

func TestMailboxBudgetsAcrossServers(t *testing.T) {
	shared := NewMemorySessionStore()
	d := &directory{user: User{ID: "person", Email: "test@example.org"}, verified: true}
	_, x := server(t, Options{Sessions: shared, Accounts: d})
	_, y := server(t, Options{Sessions: shared, Accounts: d})
	const request = `{"email":"test@example.org"}`
	for range 4 {
		do(t, x, "POST", "/auth/forgot-password", "", request, 200)
	}
	last := d.recovery
	do(t, y, "POST", "/auth/forgot-password", "", strings.Replace(request, "example.org", "EXAMPLE.ORG", 1), 429)
	if d.recovery != last {
		t.Fatal("throttled recovery still sent mail")
	}
	do(t, y, "POST", "/auth/forgot-password", "", `{"email":"other@example.org"}`, 200)
	const login = `{"email":"test@example.org","password":"incorrect"}`
	for range 12 {
		do(t, x, "POST", "/auth/sign-in", "", login, 401)
	}
	do(t, y, "POST", "/auth/sign-in", "", login, 429)
	do(t, y, "POST", "/auth/sign-in", "", strings.Replace(login, "test@", "other@", 1), 401)
}
