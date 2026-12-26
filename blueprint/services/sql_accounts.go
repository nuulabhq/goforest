package services

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"

	"github.com/nuulabhq/goforest/auth"
)

// SQLAccounts stores verified identities with at most one tenant and one
// role per account. Use a dedicated database or schema per application.
// The accounts table is independent of the session storage namespace.
type SQLAccounts struct {
	db                 *sql.DB
	dialect, dummyHash string
	enqueue            func(context.Context, string, string, string) error
}

var _ Accounts = (*SQLAccounts)(nil)
var errSQLAccount = errors.New("account unavailable")

// NewSQLAccounts uses an application-owned writable pool and a private mail
// queue. enqueue receives (context, email, purpose, token). Purposes are
// verify-email, magic and reset-password. Never log the one-use token.
// Run AutoMigrate explicitly before deploying the service.
func NewSQLAccounts(db *sql.DB, dialect string, enqueue func(context.Context, string, string, string) error) (*SQLAccounts, error) {
	if db == nil || enqueue == nil {
		return nil, errors.New("SQL accounts require a database and private delivery queue")
	}
	switch dialect {
	case "sqlite", "postgres", "mysql":
	default:
		return nil, errors.New("SQL accounts require sqlite, postgres or mysql")
	}
	dummy, err := auth.HashPassword(rand.Text())
	if err != nil {
		return nil, errSQLAccount
	}
	return &SQLAccounts{db: db, dialect: dialect, dummyHash: dummy, enqueue: enqueue}, nil
}

// AutoMigrate provisions forest_sdk_accounts. New accounts have no grants.
// Assign a tenant or role only through a trusted administration workflow.
func (d *SQLAccounts) AutoMigrate(ctx context.Context) error {
	id, email, text, engine := "TEXT", "TEXT", "TEXT", ""
	switch d.dialect {
	case "postgres":
		id, email = `TEXT COLLATE "C"`, `TEXT COLLATE "C"`
	case "mysql":
		// The default text collation can collapse two distinct local parts.
		id, email, text, engine = "VARBINARY(64)", "VARBINARY(254)", "VARBINARY(255)", " ENGINE=InnoDB"
	}
	_, err := d.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS forest_sdk_accounts (
		id `+id+` PRIMARY KEY NOT NULL,
		email `+email+` UNIQUE NOT NULL,
		password_hash TEXT NOT NULL,
		verified INTEGER NOT NULL DEFAULT 0 CHECK(verified IN (0,1)),
		disabled INTEGER NOT NULL DEFAULT 0 CHECK(disabled IN (0,1)),
		tenant_id `+text+` NOT NULL DEFAULT '',
		role `+text+` NOT NULL DEFAULT '',
		CHECK(verified=1 OR (tenant_id='' AND role=''))
	)`+engine)
	if err != nil {
		return errors.New("cannot create SQL accounts table")
	}
	return d.Ping(ctx)
}

// Ping checks that the expected schema is available without reading accounts.
func (d *SQLAccounts) Ping(ctx context.Context) error {
	rows, err := d.db.QueryContext(ctx, `SELECT id,email,password_hash,verified,disabled,tenant_id,role
		FROM forest_sdk_accounts WHERE 1=0`)
	if err != nil || rows.Close() != nil {
		return errors.New("cannot access forest_sdk_accounts, check the database and run SQLAccounts.AutoMigrate")
	}
	return nil
}

// ConfigureServices enables signup, passwords, verification, password reset
// and magic links without replacing existing handlers or development logins.
func (d *SQLAccounts) ConfigureServices(opts *Options) error {
	if opts == nil || opts.Accounts != nil || opts.Password != nil || opts.Resolve != nil || opts.SendMagic != nil {
		return errors.New("account handlers already configured or options unavailable")
	}
	opts.Accounts, opts.Password, opts.Resolve, opts.SendMagic = d, d.Password, d.Resolve, d.SendMagic
	return nil
}

// Only the domain is case insensitive. Preserve the local part exactly.
func sqlMailbox(raw string) (string, error) {
	email, err := address(raw)
	if err != nil || strings.ContainsAny(email, "\r\n") {
		return "", errSQLAccount
	}
	i := strings.LastIndexByte(email, '@')
	if i <= 0 {
		return "", errSQLAccount
	}
	email = email[:i+1] + strings.ToLower(email[i+1:])
	if len(email) > 254 {
		return "", errSQLAccount
	}
	return email, nil
}

// SignUp rotates a pending ID on re-registration so older verification links
// cannot confirm a newly submitted password. Verified and disabled accounts
// are never modified here.
func (d *SQLAccounts) SignUp(ctx context.Context, email, hash, token string) (User, error) {
	email, err := sqlMailbox(email)
	if err != nil || !validPasswordHash(hash) || token == "" {
		return User{}, errSQLAccount
	}
	u := User{ID: rand.Text(), Email: email}
	const insert = `INSERT INTO forest_sdk_accounts (id,email,password_hash) VALUES (?,?,?) `
	if d.dialect == "mysql" {
		// A no-op update can report an affected row under clientFoundRows.
		// Confirm this specific pending ID before scheduling verification.
		_, err = d.db.ExecContext(ctx, insert+`ON DUPLICATE KEY UPDATE
			id=IF(email=? AND verified=0 AND disabled=0,?,id),
			password_hash=IF(email=? AND verified=0 AND disabled=0,?,password_hash)`,
			u.ID, u.Email, hash, u.Email, u.ID, u.Email, hash)
		if err != nil {
			return User{}, errSQLAccount
		}
		var exists int
		err = d.db.QueryRowContext(ctx, `SELECT 1 FROM forest_sdk_accounts
			WHERE id=? AND email=? AND verified=0 AND disabled=0`, u.ID, u.Email).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return User{}, nil
		}
		if err != nil {
			return User{}, errSQLAccount
		}
	} else {
		result, err := d.db.ExecContext(ctx, sessionSQL(d.dialect, insert+`ON CONFLICT(email) DO UPDATE SET
			id=excluded.id, password_hash=excluded.password_hash
			WHERE forest_sdk_accounts.verified=0 AND forest_sdk_accounts.disabled=0`), u.ID, u.Email, hash)
		if err != nil {
			return User{}, errSQLAccount
		}
		n, err := result.RowsAffected()
		if err != nil || n > 1 {
			return User{}, errSQLAccount
		}
		if n == 0 {
			return User{}, nil
		}
	}
	if d.enqueue(ctx, u.Email, "verify-email", token) != nil {
		return User{}, errSQLAccount
	}
	return u, nil
}

func (d *SQLAccounts) change(ctx context.Context, q string, args ...any) error {
	result, err := d.db.ExecContext(ctx, sessionSQL(d.dialect, q), args...)
	if err != nil {
		return errSQLAccount
	}
	n, err := result.RowsAffected()
	if err != nil || n != 1 {
		return errSQLAccount
	}
	return nil
}

// VerifyEmail confirms only the current pending registration for this address.
func (d *SQLAccounts) VerifyEmail(ctx context.Context, u User) error {
	return d.change(ctx, `UPDATE forest_sdk_accounts SET verified=1
		WHERE id=? AND email=? AND verified=0 AND disabled=0`, u.ID, u.Email)
}

// ResetPassword replaces a verified account's password digest. Use the SDK
// reset endpoint to also revoke that account's sessions and pending links.
func (d *SQLAccounts) ResetPassword(ctx context.Context, u User, hash string) error {
	if !validPasswordHash(hash) {
		return errSQLAccount
	}
	return d.change(ctx, `UPDATE forest_sdk_accounts SET password_hash=?
		WHERE id=? AND email=? AND verified=1 AND disabled=0`, hash, u.ID, u.Email)
}

func (d *SQLAccounts) active(ctx context.Context, email string) (User, string, error) {
	email, err := sqlMailbox(email)
	if err != nil {
		return User{}, "", err
	}
	var u User
	var role, hash string
	err = d.db.QueryRowContext(ctx, sessionSQL(d.dialect, `SELECT id,email,tenant_id,role,password_hash
		FROM forest_sdk_accounts WHERE email=? AND verified=1 AND disabled=0`), email).Scan(&u.ID, &u.Email, &u.TenantID, &role, &hash)
	if err != nil {
		return User{}, "", err
	}
	if role != "" {
		u.Roles = []string{role}
	}
	return u, hash, nil
}

// Password also runs password verification for missing or disabled accounts.
func (d *SQLAccounts) Password(ctx context.Context, email, password string) (User, error) {
	u, hash, err := d.active(ctx, email)
	if err != nil || !validPasswordHash(hash) {
		hash = d.dummyHash
		err = errSQLAccount
	}
	if !auth.VerifyPassword(password, hash) || err != nil {
		return User{}, errSQLAccount
	}
	return u, nil
}

// Resolve reloads current grants and checks the requested membership.
func (d *SQLAccounts) Resolve(ctx context.Context, current User, tenant string) (User, error) {
	u, _, err := d.active(ctx, current.Email)
	if err != nil || u.ID != current.ID || u.TenantID != tenant {
		return User{}, errSQLAccount
	}
	return u, nil
}

func (d *SQLAccounts) link(ctx context.Context, email, token, purpose string) (User, error) {
	u, _, err := d.active(ctx, email)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, nil
	}
	if err != nil || token == "" || d.enqueue(ctx, u.Email, purpose, token) != nil {
		return User{}, errSQLAccount
	}
	return u, nil
}

// ForgotPassword queues recovery for an active verified address.
func (d *SQLAccounts) ForgotPassword(ctx context.Context, email, token string) (User, error) {
	return d.link(ctx, email, token, "reset-password")
}

// SendMagic queues a one-use login link for an active verified address.
func (d *SQLAccounts) SendMagic(ctx context.Context, email, token string) (User, error) {
	return d.link(ctx, email, token, "magic")
}
