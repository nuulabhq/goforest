// Package sdkaccounts demonstrates a small, application-owned SQLite directory
// for Forest SDK services. The application supplies a private delivery queue.
package sdkaccounts

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/mail"
	"strings"

	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/blueprint/services"
)

type Purpose string

const (
	Verify Purpose = "verify-email"
	Reset  Purpose = "reset-password"
	Magic  Purpose = "magic"
)

// Enqueue accepts sensitive, one-use tokens. Submit work to a private queue
// without waiting for mail delivery, and return an error if it cannot accept it.
type Enqueue func(ctx context.Context, email string, purpose Purpose, token string) error

type Directory struct {
	db        *sql.DB
	enqueue   Enqueue
	dummyHash string
}

var _ services.Accounts = (*Directory)(nil)

var errUnavailable = errors.New("account unavailable")

// New initializes a dedicated SQLite table. The caller owns db and its lifetime.
func New(ctx context.Context, db *sql.DB, enqueue Enqueue) (*Directory, error) {
	if db == nil || enqueue == nil {
		return nil, errors.New("provide a SQLite database and private delivery queue")
	}
	_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS sdk_accounts (
		id TEXT PRIMARY KEY NOT NULL,
		email TEXT UNIQUE NOT NULL,
		password_hash TEXT NOT NULL,
		verified INTEGER NOT NULL DEFAULT 0 CHECK(verified IN (0,1)),
		disabled INTEGER NOT NULL DEFAULT 0 CHECK(disabled IN (0,1)),
		tenant_id TEXT NOT NULL DEFAULT '',
		role TEXT NOT NULL DEFAULT '',
		CHECK(verified=1 OR (tenant_id='' AND role=''))
	)`)
	if err != nil {
		return nil, err
	}
	dummy, err := auth.HashPassword(rand.Text())
	if err != nil {
		return nil, err
	}
	return &Directory{db: db, enqueue: enqueue, dummyHash: dummy}, nil
}

// ConfigureServices plugs the directory into services.FromEnv. Avoid silently
// replacing the development account or another application's auth handlers.
func (d *Directory) ConfigureServices(opts *services.Options) error {
	if opts == nil || opts.Accounts != nil || opts.Password != nil || opts.Resolve != nil || opts.SendMagic != nil {
		return errors.New("account handlers already configured or options unavailable")
	}
	opts.Accounts = d
	opts.Password = d.Password
	opts.Resolve = d.Resolve
	opts.SendMagic = d.SendMagic
	return nil
}

// Preserve the local part exactly. Only the domain is case insensitive here.
func mailbox(input string) (string, error) {
	input = strings.TrimSpace(input)
	a, err := mail.ParseAddress(input)
	if err != nil || a.Address != input || len(input) > 254 || strings.ContainsAny(input, "\r\n") {
		return "", errUnavailable
	}
	i := strings.LastIndexByte(input, '@')
	if i <= 0 {
		return "", errUnavailable
	}
	return input[:i+1] + strings.ToLower(input[i+1:]), nil
}

// SignUp receives only a Forest-generated digest. Replacing an unverified
// signup rotates its account ID so an earlier link cannot confirm a newer
// password. A verified or disabled account is never changed by a signup.
func (d *Directory) SignUp(ctx context.Context, email, hash, token string) (services.User, error) {
	email, err := mailbox(email)
	if err != nil || hash == "" || token == "" {
		return services.User{}, errUnavailable
	}
	u := services.User{ID: rand.Text(), Email: email}
	res, err := d.db.ExecContext(ctx, `INSERT INTO sdk_accounts(id,email,password_hash)
		VALUES(?,?,?) ON CONFLICT(email) DO UPDATE SET
		id=excluded.id, password_hash=excluded.password_hash
		WHERE sdk_accounts.verified=0 AND sdk_accounts.disabled=0`, u.ID, u.Email, hash)
	if err != nil {
		return services.User{}, err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return services.User{}, err
	}
	if err := d.enqueue(ctx, u.Email, Verify, token); err != nil {
		return services.User{}, err
	}
	return u, nil
}

func changeOne(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return errUnavailable
	}
	return nil
}

func (d *Directory) VerifyEmail(ctx context.Context, u services.User) error {
	return changeOne(d.db.ExecContext(ctx, `UPDATE sdk_accounts SET verified=1
		WHERE id=? AND email=? AND verified=0 AND disabled=0`, u.ID, u.Email))
}

func (d *Directory) ResetPassword(ctx context.Context, u services.User, hash string) error {
	if hash == "" {
		return errUnavailable
	}
	return changeOne(d.db.ExecContext(ctx, `UPDATE sdk_accounts SET password_hash=?
		WHERE id=? AND email=? AND verified=1 AND disabled=0`, hash, u.ID, u.Email))
}

// Every lookup takes grants from the current application record.
func (d *Directory) active(ctx context.Context, email string) (services.User, string, error) {
	email, err := mailbox(email)
	if err != nil {
		return services.User{}, "", err
	}
	var u services.User
	var role, hash string
	err = d.db.QueryRowContext(ctx, `SELECT id,email,tenant_id,role,password_hash FROM sdk_accounts
		WHERE email=? AND verified=1 AND disabled=0`, email).Scan(&u.ID, &u.Email, &u.TenantID, &role, &hash)
	if err != nil {
		return services.User{}, "", err
	}
	if role != "" {
		u.Roles = []string{role}
	}
	return u, hash, nil
}

func (d *Directory) Password(ctx context.Context, email, password string) (services.User, error) {
	u, hash, err := d.active(ctx, email)
	// Also perform the password derivation for unknown and disabled accounts.
	if err != nil {
		hash = d.dummyHash
	}
	if !auth.VerifyPassword(password, hash) || err != nil {
		return services.User{}, errUnavailable
	}
	return u, nil
}

func (d *Directory) Resolve(ctx context.Context, current services.User, tenant string) (services.User, error) {
	u, _, err := d.active(ctx, current.Email)
	if err != nil || u.ID != current.ID || u.TenantID != tenant {
		return services.User{}, errUnavailable
	}
	return u, nil
}

func (d *Directory) link(ctx context.Context, email, token string, purpose Purpose) (services.User, error) {
	u, _, err := d.active(ctx, email)
	if errors.Is(err, sql.ErrNoRows) {
		return services.User{}, nil
	}
	if err != nil || token == "" {
		return services.User{}, errUnavailable
	}
	if err := d.enqueue(ctx, u.Email, purpose, token); err != nil {
		return services.User{}, err
	}
	return u, nil
}

func (d *Directory) ForgotPassword(ctx context.Context, email, token string) (services.User, error) {
	return d.link(ctx, email, token, Reset)
}

func (d *Directory) SendMagic(ctx context.Context, email, token string) (services.User, error) {
	return d.link(ctx, email, token, Magic)
}
