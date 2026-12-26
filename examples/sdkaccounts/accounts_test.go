package sdkaccounts

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/api"
	"github.com/nuulabhq/goforest/blueprint/services"
	_ "modernc.org/sqlite"
)

func openDirectory(t *testing.T, enqueue Enqueue) *Directory {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	d, err := New(t.Context(), db, enqueue)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSDKAccountLifecycle(t *testing.T) {
	const email = "one@example.org"
	mail := map[Purpose]string{}
	deliveries := 0
	d := openDirectory(t, func(_ context.Context, to string, purpose Purpose, token string) error {
		if to != email || token == "" {
			t.Fatal("invalid delivery")
		}
		deliveries++
		mail[purpose] = token
		return nil
	})
	for _, key := range []string{"FOREST_PUBLIC_URL", "FOREST_SDK_EMAIL", "FOREST_SDK_PASSWORD_HASH", "FOREST_STORAGE_DIR"} {
		t.Setenv(key, "")
	}
	s, err := services.FromEnv(blueprint.Document{}, api.Options{}, d.ConfigureServices)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	app := forest.New(nil)
	s.Register(app.Router())
	post := func(path string, fields map[string]string, status int) []byte {
		t.Helper()
		body, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "/auth/"+path, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("POST %s returned %d, expected %d", path, w.Code, status)
		}
		for _, v := range mail {
			if bytes.Contains(w.Body.Bytes(), []byte(v)) {
				t.Fatal("private delivery token in HTTP response")
			}
		}
		return w.Body.Bytes()
	}
	session := func(body []byte) services.Session {
		t.Helper()
		var out services.Session
		if json.Unmarshal(body, &out) != nil || out.User.ID == "" || out.AccessToken == "" || out.RefreshToken == "" {
			t.Fatal("missing session")
		}
		return out
	}
	password := rand.Text()
	login := map[string]string{"email": email, "password": password}
	known := map[string]string{"email": email}
	missing := map[string]string{"email": "absent@example.org"}
	token := func(value string) map[string]string { return map[string]string{"token": value} }
	post("sign-up", map[string]string{"email": email, "password": password, "role": "admin"}, 400)
	post("sign-up", map[string]string{"email": email, "password": rand.Text()}, 201)
	first := mail[Verify]
	ack := post("sign-up", login, 201)
	if first == mail[Verify] || deliveries != 2 {
		t.Fatal("expected fresh verification")
	}
	post("verify-email", token(first), 400)
	post("sign-in", login, 401)
	post("magic", known, 201)
	post("forgot-password", known, 201)
	if deliveries != 2 {
		t.Fatal("unverified account received a sign-in or reset link")
	}
	post("verify-email", token(mail[Verify]), 201)
	post("verify-email", token(mail[Verify]), 400)
	if !bytes.Equal(ack, post("sign-up", map[string]string{"email": email, "password": rand.Text()}, 201)) || deliveries != 2 {
		t.Fatal("repeated registration revealed or changed the verified account")
	}
	a := session(post("sign-in", login, 201))
	if a.User.Email != email || len(a.User.Roles) != 0 || a.User.TenantID != "" {
		t.Fatal("unexpected signup grants")
	}
	var hash string
	if err := d.db.QueryRow("SELECT password_hash FROM sdk_accounts WHERE id=?", a.User.ID).Scan(&hash); err != nil || hash == password || !auth.VerifyPassword(password, hash) {
		t.Fatal("expected a Forest password digest")
	}
	// Apply a private server-side membership and observe it on a fresh sign-in.
	if _, err := d.db.Exec("UPDATE sdk_accounts SET tenant_id='north',role='reader' WHERE id=?", a.User.ID); err != nil {
		t.Fatal(err)
	}
	b := session(post("sign-in", login, 201))
	if !slices.Equal(b.User.Roles, []string{"reader"}) || b.User.TenantID != "north" {
		t.Fatal("missing current grants")
	}
	post("switch", map[string]string{"refresh_token": b.RefreshToken, "tenant_id": "south"}, 401)
	if _, err := d.db.Exec("UPDATE sdk_accounts SET role='' WHERE id=?", b.User.ID); err != nil {
		t.Fatal(err)
	}
	refreshed := session(post("refresh", map[string]string{"refresh_token": b.RefreshToken}, 201))
	if len(refreshed.User.Roles) != 0 {
		t.Fatal("stale grant was retained")
	}
	for _, path := range []string{"magic", "forgot-password"} {
		if !bytes.Equal(post(path, missing, 201), post(path, known, 201)) {
			t.Fatal("response revealed account membership")
		}
	}
	if deliveries != 4 {
		t.Fatal("unexpected recovery delivery count")
	}
	session(post("verify", token(mail[Magic]), 201))
	post("verify", token(mail[Magic]), 401)
	post("magic", known, 201)
	newPassword := rand.Text()
	reset := map[string]string{"token": mail[Reset], "password": newPassword}
	post("reset-password", reset, 201)
	post("reset-password", reset, 400)
	post("verify", token(mail[Magic]), 401)
	post("refresh", map[string]string{"refresh_token": refreshed.RefreshToken}, 401)
	post("sign-in", login, 401)
	login["password"] = newPassword
	session(post("sign-in", login, 201))
}

func TestAccountStatusAndPrivateDelivery(t *testing.T) {
	ctx := t.Context()
	reject := true
	d := openDirectory(t, func(_ context.Context, _ string, _ Purpose, _ string) error {
		if reject {
			return errors.New("queue full")
		}
		return nil
	})
	const email = "example@mail.example"
	password := rand.Text()
	hash, err := auth.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	if u, err := d.SignUp(ctx, email, hash, rand.Text()); err == nil || u.ID != "" {
		t.Fatal("ignored delivery failure")
	}
	reject = false
	u, err := d.SignUp(ctx, email, hash, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	wrong := u
	wrong.Email = "other@mail.example"
	if d.VerifyEmail(ctx, wrong) == nil {
		t.Fatal("verification ignored a changed mailbox")
	}
	if err := d.VerifyEmail(ctx, u); err != nil {
		t.Fatal(err)
	}
	if d.ResetPassword(ctx, wrong, hash) == nil {
		t.Fatal("reset ignored a changed mailbox")
	}
	if _, err := d.Password(ctx, strings.ToUpper(email), password); err == nil {
		t.Fatal("mailbox local-part alias unexpectedly accepted")
	}
	if _, err := d.db.Exec("UPDATE sdk_accounts SET disabled=1 WHERE id=?", u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Password(ctx, email, password); err == nil {
		t.Fatal("disabled sign-in succeeded")
	}
	if _, err := d.Resolve(ctx, u, u.TenantID); err == nil {
		t.Fatal("disabled refresh succeeded")
	}
	if u, err := d.SendMagic(ctx, email, rand.Text()); err != nil || u.ID != "" {
		t.Fatal("disabled account received credentials")
	}
	if d.ResetPassword(ctx, u, hash) == nil {
		t.Fatal("reset on disabled account accepted")
	}
	if err := d.ConfigureServices(&services.Options{Accounts: d}); err == nil {
		t.Fatal("overwrote configured handlers")
	}
}
