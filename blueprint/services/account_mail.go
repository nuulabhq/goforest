package services

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"strings"
	"time"

	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/mail"
)

// AccountMail persists encrypted, short-lived verification, reset and login
// mail. Workers share the table and claim deliveries with conditional updates.
// Each caller owns the database, session store and mail provider it passes in.
type AccountMail struct {
	sql      *SQLSessionStore
	sessions SessionStore
	cipher   *auth.Cipher
	mailer   *mail.Mailer
	name     string
}
type accountMessage struct{ Email, Purpose, Code string }

// NewAccountMail uses the same database as SQLAccounts. It checks that a
// pending delivery still belongs to the user before sending the code.
func NewAccountMail(db *sql.DB, dialect, namespace string, sessions SessionStore, cipher *auth.Cipher, mailer *mail.Mailer, appName string) (*AccountMail, error) {
	store, err := NewSQLSessionStore(db, dialect, namespace)
	if err != nil {
		return nil, err
	}
	if sessions == nil || cipher == nil || mailer == nil {
		return nil, errors.New("account mail requires sessions, encryption and a mailer")
	}
	appName = strings.TrimSpace(appName)
	if appName == "" {
		appName = "Forest"
	}
	if len(appName) > 100 || strings.ContainsAny(appName, "\r\n") {
		return nil, errors.New("invalid account mail app name")
	}
	return &AccountMail{store, sessions, cipher, mailer, appName}, nil
}
func (q *AccountMail) AutoMigrate(ctx context.Context) error {
	key, blob := "TEXT", "BLOB"
	inline, engine := "", ""
	switch q.sql.dialect {
	case "postgres":
		key, blob = `VARCHAR(128) COLLATE "C"`, "BYTEA"
	case "mysql":
		key, blob = "VARBINARY(128)", "MEDIUMBLOB"
		inline = ", INDEX forest_sdk_mail_due(namespace, due_at, id)"
		engine = " ENGINE=InnoDB"
	}
	ddl := `CREATE TABLE IF NOT EXISTS forest_sdk_mail (
 namespace ` + key + ` NOT NULL, id ` + key + ` NOT NULL, payload ` + blob + ` NOT NULL,
 due_at BIGINT NOT NULL, expires_at BIGINT NOT NULL, attempts INTEGER NOT NULL,
 lease ` + key + ` NOT NULL, PRIMARY KEY (namespace, id)` + inline + ")" + engine
	if _, err := q.sql.db.ExecContext(ctx, ddl); err != nil {
		return errors.New("cannot provision account mail table")
	}
	if inline == "" {
		if _, err := q.sql.db.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS forest_sdk_mail_due ON forest_sdk_mail(namespace, due_at, id)"); err != nil {
			return errors.New("cannot create mail index")
		}
	}
	return q.Ping(ctx)
}
func (q *AccountMail) Ping(ctx context.Context) error {
	rows, err := q.sql.db.QueryContext(ctx, "SELECT namespace,id,payload,due_at,expires_at,attempts,lease FROM forest_sdk_mail WHERE 1=0")
	if err != nil {
		return errors.New("account mail table unavailable")
	}
	return rows.Close()
}
func accountPurpose(purpose string) (string, string) {
	switch purpose {
	case "verify-email":
		return verifyPurpose, "Verify your email"
	case "reset-password":
		return resetPurpose, "Reset your password"
	case "magic":
		return "", "Sign in"
	}
	return "", ""
}
func (q *AccountMail) aad(id string) []byte {
	return []byte("forest-mail-v1:" + q.sql.namespace + ":" + id)
}

// Enqueue is the delivery callback for NewSQLAccounts. The worker waits for
// the corresponding login challenge to be published before sending a code.
func (q *AccountMail) Enqueue(ctx context.Context, email, purpose, code string) error {
	_, title := accountPurpose(purpose)
	if _, err := address(email); err != nil || title == "" || len(code) < 32 || len(code) > 128 {
		return errors.New("invalid account message")
	}
	raw, err := json.Marshal(accountMessage{email, purpose, code})
	if err != nil {
		return errors.New("cannot prepare account message")
	}
	id := token()
	data, err := q.cipher.Encrypt(raw, q.aad(id))
	if err != nil {
		return errors.New("cannot protect account message")
	}
	_, err = q.sql.db.ExecContext(ctx, q.sql.query(`INSERT INTO forest_sdk_mail(namespace,id,payload,due_at,expires_at,attempts,lease)
 VALUES(?,?,?,@now+500,@now+300000,0,'')`), q.sql.namespace, id, data)
	if err != nil {
		return errors.New("cannot queue account mail")
	}
	return nil
}

func (q *AccountMail) valid(ctx context.Context, msg accountMessage, purpose string) (bool, error) {
	raw, err := q.sessions.Get(ctx, "once:"+fingerprint("login:"+purpose+"\x00"+msg.Code))
	if err != nil || raw == nil {
		return false, err
	}
	cipher, err := auth.NewCipherFromSecret(msg.Code)
	if err != nil {
		return false, err
	}
	data, err := cipher.Decrypt(raw, []byte("login:"+purpose))
	if err != nil {
		return false, err
	}
	var ch challenge
	if err := json.Unmarshal(data, &ch); err != nil {
		return false, err
	}
	if ch.User.ID == "" || ch.User.Email != msg.Email {
		return false, nil
	}
	raw, err = q.sessions.Get(ctx, accountKey(ch.User.ID))
	if err != nil {
		return false, err
	}
	var state accountSessions
	if raw != nil && json.Unmarshal(raw, &state) != nil {
		return false, unavailable()
	}
	if state.Generation != ch.Generation || time.Now().Before(state.ResetUntil) {
		return false, nil
	}
	// Re-registering an unverified email rotates its account ID. A pending
	// message for the earlier ID must not arrive after the new one.
	verified := 1
	if purpose == verifyPurpose {
		verified = 0
	}
	var exists int
	err = q.sql.db.QueryRowContext(ctx, q.sql.query(`SELECT 1 FROM forest_sdk_accounts
		WHERE id=? AND email=? AND verified=? AND disabled=0`), ch.User.ID, msg.Email, verified).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// DeliverOne processes at most one due item. A failed attempt keeps the
// original code, with backoff and an absolute five-minute deadline. Like any
// external send, a crash after acceptance may result in duplicate delivery.
func (q *AccountMail) DeliverOne(ctx context.Context) (bool, error) {
	s := q.sql
	var id string
	var raw []byte
	var attempts int
	var expired int
	err := s.db.QueryRowContext(ctx, s.query(`SELECT id,payload,attempts,CASE WHEN expires_at<=@now THEN 1 ELSE 0 END
 FROM forest_sdk_mail WHERE namespace=? AND due_at<=@now ORDER BY due_at,id LIMIT 1`), s.namespace).Scan(&id, &raw, &attempts, &expired)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, sessionDBError(ctx)
	}
	lease := token()
	r, err := s.db.ExecContext(ctx, s.query(`UPDATE forest_sdk_mail SET lease=?,due_at=@now+45000,attempts=attempts+1
 WHERE namespace=? AND id=? AND due_at<=@now AND attempts=?`), lease, s.namespace, id, attempts)
	if err != nil {
		return false, sessionDBError(ctx)
	}
	n, err := r.RowsAffected()
	if err != nil {
		return false, sessionDBError(ctx)
	}
	if n != 1 {
		return false, nil
	}
	remove := func() (bool, error) {
		if _, err := s.db.ExecContext(ctx, s.query("DELETE FROM forest_sdk_mail WHERE namespace=? AND id=? AND lease=?"), s.namespace, id, lease); err != nil {
			return true, sessionDBError(ctx)
		}
		return true, nil
	}
	if expired != 0 {
		return remove()
	}
	retry := func(failure error) (bool, error) {
		delay := min(60000, 1000<<min(attempts, 6))
		if _, err := s.db.ExecContext(ctx, s.query(`UPDATE forest_sdk_mail SET due_at=@now+?,lease='' WHERE namespace=? AND id=? AND lease=?`), delay, s.namespace, id, lease); err != nil {
			return true, sessionDBError(ctx)
		}
		return true, failure
	}
	var msg accountMessage
	data, err := q.cipher.Decrypt(raw, q.aad(id))
	if err != nil || json.Unmarshal(data, &msg) != nil {
		return retry(errors.New("account mail decryption failed"))
	}
	purpose, title := accountPurpose(msg.Purpose)
	if title == "" {
		return remove()
	}
	valid, err := q.valid(ctx, msg, purpose)
	if err != nil {
		return retry(errors.New("account mail validation unavailable"))
	}
	if !valid {
		// Enqueue can precede the challenge by a short interval. Already
		// consumed or superseded challenges are discarded without reissuing.
		if attempts < 3 {
			return retry(nil)
		}
		return remove()
	}
	subject := title + " · " + q.name
	const warning = "This code expires five minutes after it was requested. Enter it only in the app where you requested it. If this wasn't you, ignore this email."
	m := mail.Message{To: []string{msg.Email}, Subject: subject,
		Text: fmt.Sprintf("%s\n\n%s\n\n%s", subject, msg.Code, warning),
		HTML: fmt.Sprintf("<h1>%s</h1><p><code style=\"overflow-wrap:anywhere\">%s</code></p><p>%s</p>", html.EscapeString(subject), html.EscapeString(msg.Code), warning)}
	delivery, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := q.mailer.Send(delivery, m); err != nil {
		return retry(errors.New("account mail delivery failed"))
	}
	return remove()
}

// Run serves the shared delivery queue until the context is cancelled. It
// reports sanitized failures without including recipients or provider bodies.
func (q *AccountMail) Run(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		sent, err := q.DeliverOne(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Warn("account mail worker", "error", err)
		}
		if sent {
			timer.Reset(20 * time.Millisecond)
		} else {
			timer.Reset(time.Second)
		}
	}
}
