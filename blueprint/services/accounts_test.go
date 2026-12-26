package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/auth"
)

type directory struct {
	user                       User
	signup, password, recovery string
	verified                   bool
}

func (d *directory) SignUp(_ context.Context, email, hash, token string) (User, error) {
	if d.user.ID != "" {
		return User{}, errors.New("duplicate")
	}
	d.user = User{ID: "user", Email: email}
	d.signup = token
	d.password = hash
	return d.user, nil
}
func (d *directory) VerifyEmail(_ context.Context, u User) error {
	if d.user.ID != u.ID {
		return errors.New("account missing")
	}
	d.verified = true
	return nil
}
func (d *directory) ForgotPassword(_ context.Context, email, token string) (User, error) {
	if d.user.Email != email {
		return User{}, nil
	}
	d.recovery = token
	return d.user, nil
}
func (d *directory) ResetPassword(_ context.Context, u User, hash string) error {
	if d.user.ID != u.ID {
		return errors.New("account missing")
	}
	d.password = hash
	return nil
}
func (d *directory) Password(_ context.Context, email, password string) (User, error) {
	if !d.verified || d.user.Email != email || !auth.VerifyPassword(password, d.password) {
		return User{}, errors.New("denied")
	}
	return d.user, nil
}

func TestAccountRecovery(t *testing.T) {
	d := new(directory)
	_, app := server(t, Options{Accounts: d, Password: d.Password})
	const signup = `{"email":"example@example.org","password":"a long local testing password"}`
	const replacement = `{"email":"example@example.org","password":"a new local testing password"}`
	const forgot = `{"email":"example@example.org"}`
	do(t, app, "POST", "/auth/sign-up", "", `{"email":"example@example.org","password":"short"}`, 400)
	do(t, app, "POST", "/auth/sign-up", "", signup, 200)
	if !strings.HasPrefix(d.password, "pbkdf2-sha256$") || d.signup == "" {
		t.Fatal("missing signup")
	}
	do(t, app, "POST", "/auth/sign-in", "", signup, 401)
	link := fmt.Sprintf(`{"token":%q}`, d.signup)
	do(t, app, "POST", "/auth/verify-email", "", link, 200)
	do(t, app, "POST", "/auth/verify-email", "", link, 400)
	a := read[Session](t, do(t, app, "POST", "/auth/sign-in", "", signup, 200))
	b := read[Session](t, do(t, app, "POST", "/auth/sign-in", "", signup, 200))
	missing := do(t, app, "POST", "/auth/forgot-password", "", `{"email":"other@example.org"}`, 200)
	known := do(t, app, "POST", "/auth/forgot-password", "", forgot, 200)
	if missing != known || d.recovery == "" {
		t.Fatal("recovery disclosed account")
	}
	proof := func(v string) string { return fmt.Sprintf(`{"token":%q,"password":"a new local testing password"}`, v) }
	old := proof(d.recovery)
	do(t, app, "POST", "/auth/forgot-password", "", forgot, 200)
	reset := proof(d.recovery)
	do(t, app, "POST", "/auth/reset-password", "", reset, 200)
	do(t, app, "POST", "/auth/reset-password", "", reset, 400)
	do(t, app, "POST", "/auth/reset-password", "", old, 400)
	do(t, app, "GET", "/auth/user", a.AccessToken, "", 401)
	do(t, app, "POST", "/auth/refresh", "", fmt.Sprintf(`{"refresh_token":%q}`, b.RefreshToken), 401)
	do(t, app, "POST", "/auth/sign-in", "", signup, 401)
	do(t, app, "POST", "/auth/sign-in", "", replacement, 200)
}
func TestAccountsRequireConfiguration(t *testing.T) {
	_, app := server(t, Options{})
	for _, path := range []string{"sign-up", "forgot-password", "verify-email", "reset-password", "anonymous", "magic"} {
		do(t, app, "POST", "/auth/"+path, "", "{}", 404)
	}
}
