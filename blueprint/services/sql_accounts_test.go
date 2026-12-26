package services

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
)

func TestSQLAccountsConfiguration(t *testing.T) {
	a, _ := sqlSessionReplicas(t, "sqlite")
	queue := func(_ context.Context, _, _, token string) error {
		return errors.New("private delivery failed " + token)
	}
	if _, err := NewSQLAccounts(nil, "sqlite", queue); err == nil {
		t.Fatal("nil database accepted")
	}
	if _, err := NewSQLAccounts(a.db, "sqlite", nil); err == nil {
		t.Fatal("nil queue accepted")
	}
	if _, err := NewSQLAccounts(a.db, "invalid", queue); err == nil {
		t.Fatal("invalid dialect accepted")
	}
	d, err := NewSQLAccounts(a.db, "sqlite", queue)
	if err != nil {
		t.Fatal(err)
	}
	if err = d.ConfigureServices(nil); err == nil {
		t.Fatal("nil options accepted")
	}
	if err = d.ConfigureServices(&Options{Accounts: d}); err == nil {
		t.Fatal("existing account callbacks replaced")
	}
	if err = d.AutoMigrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashPassword(rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	token := rand.Text()
	for _, tc := range []struct{ email, digest string }{
		{"tester@example.test", "cleartext"},
		{"Display <name@example.test>", hash},
		{"tester@example.test", hash}, // valid input, failing mail queue
	} {
		if u, err := d.SignUp(t.Context(), tc.email, tc.digest, token); err == nil || u.ID != "" || strings.Contains(err.Error(), token) {
			t.Fatal("invalid signup or failed mail delivery did not fail closed")
		}
	}
}

func TestSQLAccountsAcrossServers(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres", "mysql"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			a, b := sqlSessionReplicas(t, dialect)
			if err := a.AutoMigrate(ctx); err != nil {
				t.Fatal(err)
			}
			const email = "Ada@example.test"
			inbox := map[string]string{}
			deliveries := 0
			enqueue := func(_ context.Context, to, purpose, token string) error {
				if to != email || token == "" {
					t.Fatal("invalid delivery")
				}
				deliveries++
				inbox[purpose] = token
				return nil
			}
			replica := func(store *SQLSessionStore, migrate bool) *forest.App {
				dir, err := NewSQLAccounts(store.db, dialect, enqueue)
				if err != nil {
					t.Fatal(err)
				}
				if migrate {
					if err = dir.Ping(ctx); err == nil {
						t.Fatal("constructor performed DDL or reported an unmigrated directory ready")
					}
					if err = dir.AutoMigrate(ctx); err != nil {
						t.Fatal(err)
					}
				}
				if err = dir.Ping(ctx); err != nil {
					t.Fatal(err)
				}
				opts := Options{Sessions: store}
				if err = dir.ConfigureServices(&opts); err != nil {
					t.Fatal(err)
				}
				_, app := server(t, opts)
				return app
			}
			first, second := replica(a, true), replica(b, false)
			post := func(app *forest.App, path string, v map[string]string, want int) string {
				t.Helper()
				raw, err := json.Marshal(v)
				if err != nil {
					t.Fatal(err)
				}
				response := do(t, app, "POST", "/auth/"+path, "", string(raw), want)
				for _, code := range inbox {
					if strings.Contains(response, code) {
						t.Fatal("private delivery token returned to caller")
					}
				}
				return response
			}
			password := rand.Text()
			login := map[string]string{"email": "Ada@EXAMPLE.test", "password": password}
			link := func(code string) map[string]string { return map[string]string{"token": code} }
			known := map[string]string{"email": email}
			ack := post(first, "sign-up", login, 200)
			old := inbox["verify-email"]
			post(second, "sign-up", login, 200)
			if old == "" || old == inbox["verify-email"] {
				t.Fatal("missing updated verification")
			}
			post(first, "verify-email", link(old), 400)
			post(second, "sign-in", login, 401)
			post(first, "verify-email", link(inbox["verify-email"]), 200)
			if post(second, "sign-up", map[string]string{"email": email, "password": rand.Text()}, 200) != ack || deliveries != 2 {
				t.Fatal("re-registration replaced an existing account or changed response")
			}
			initial := read[Session](t, post(first, "sign-in", login, 200))
			if initial.User.Email != email || initial.User.TenantID != "" || len(initial.User.Roles) != 0 {
				t.Fatal("unexpected signup grants")
			}
			if _, err := a.db.ExecContext(ctx, sessionSQL(dialect, "UPDATE forest_sdk_accounts SET role=?, tenant_id=? WHERE id=?"), "staff", "north", initial.User.ID); err != nil {
				t.Fatal("cannot assign test membership")
			}
			staff := read[Session](t, post(second, "sign-in", login, 200))
			if staff.User.TenantID != "north" || !slices.Equal(staff.User.Roles, []string{"staff"}) {
				t.Fatal("missing server-side grants")
			}
			post(first, "switch", map[string]string{"tenant_id": "other", "refresh_token": staff.RefreshToken}, 401)
			post(first, "forgot-password", map[string]string{"email": "ada@example.test"}, 200)
			if deliveries != 2 {
				t.Fatal("mailbox local part was folded")
			}
			post(first, "magic", known, 200)
			magic := read[Session](t, post(second, "verify", link(inbox["magic"]), 200))
			post(second, "forgot-password", known, 200)
			newPassword := rand.Text()
			reset := map[string]string{"token": inbox["reset-password"], "password": newPassword}
			post(first, "reset-password", reset, 200)
			post(second, "reset-password", reset, 400)
			for _, s := range []Session{initial, staff, magic} {
				do(t, second, "GET", "/auth/user", s.AccessToken, "", 401)
			}
			post(first, "sign-in", login, 401)
			login["password"] = newPassword
			current := read[Session](t, post(second, "sign-in", login, 200))
			if _, err := a.db.ExecContext(ctx, sessionSQL(dialect, "UPDATE forest_sdk_accounts SET disabled=1 WHERE id=?"), current.User.ID); err != nil {
				t.Fatal("cannot disable test account")
			}
			post(first, "refresh", map[string]string{"refresh_token": current.RefreshToken}, 401)
			post(second, "magic", known, 200)
			post(first, "sign-up", login, 200)
			if deliveries != 4 {
				t.Fatal("disabled account received email")
			}
		})
	}
}
