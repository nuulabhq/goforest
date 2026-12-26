package mail

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"time"
)

// SMTPConfig configures the pure-Go SMTP driver. Authenticated and remote
// connections require encryption. Port 465 selects implicit TLS by default.
type SMTPConfig struct {
	Host        string
	Port        int
	Username    string
	Password    string
	UseTLS      bool
	UseStartTLS bool
	Timeout     time.Duration
}

// SMTPDriver sends MIME messages via net/smtp over implicit TLS or STARTTLS.
type SMTPDriver struct {
	cfg         SMTPConfig
	tls         *tls.Config
	accessToken AccessToken
}

// NewSMTPDriver constructs an SMTP driver. For an unauthenticated loopback
// development server, leave both TLS flags off to allow cleartext.
func NewSMTPDriver(c SMTPConfig) *SMTPDriver {
	if c.Port == 0 {
		c.Port = 587
		if c.UseTLS {
			c.Port = 465
		}
	}
	if c.Port == 465 && !c.UseStartTLS {
		c.UseTLS = true
	}
	if c.Timeout <= 0 {
		c.Timeout = 15 * time.Second
	}
	return &SMTPDriver{cfg: c, tls: &tls.Config{ServerName: c.Host, MinVersion: tls.VersionTLS12}}
}

// NewOAuthSMTPDriver authenticates using SASL XOAUTH2 over TLS. Source
// is invoked for each message, so it can refresh credentials as needed.
func NewOAuthSMTPDriver(c SMTPConfig, source AccessToken) (*SMTPDriver, error) {
	if source == nil || c.Username == "" || !clean(c.Username) || strings.Contains(c.Username, "\x01") || c.Password != "" {
		return nil, errors.New("mail: supply a valid username and OAuth token source without a password")
	}
	d := NewSMTPDriver(c)
	d.accessToken = source
	return d, nil
}

type oauthSMTP struct{ username, token string }

func (a oauthSMTP) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if !server.TLS {
		return "", nil, errors.New("mail: SMTP OAuth requires TLS")
	}
	return "XOAUTH2", []byte("user=" + a.username + "\x01auth=Bearer " + a.token + "\x01\x01"), nil
}
func (oauthSMTP) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return []byte{}, nil
	}
	return nil, nil
}

func (s *SMTPDriver) Send(ctx context.Context, msg Message) error {
	e, err := parseMessage(msg)
	if err != nil {
		return err
	}
	c := s.cfg
	if !validHost(c.Host) || c.Port < 1 || c.Port > 65535 || !clean(c.Username) || !clean(c.Password) || (c.Username == "" && c.Password != "") {
		return errors.New("mail: invalid SMTP configuration")
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	fail := func(stage string, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		status := 0
		if smtpErr, ok := errors.AsType[*textproto.Error](err); ok {
			status = smtpErr.Code
		}
		return &DeliveryError{Provider: "smtp", StatusCode: status, Stage: stage}
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(c.Host, strconv.Itoa(c.Port)))
	if err != nil {
		return fail("connect", err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err = conn.SetDeadline(deadline); err != nil {
		return fail("deadline", err)
	}
	wire := conn
	if c.UseTLS {
		secured := tls.Client(conn, s.tls)
		if err = secured.HandshakeContext(ctx); err != nil {
			return fail("TLS", err)
		}
		wire = secured
	}
	client, err := smtp.NewClient(wire, c.Host)
	if err != nil {
		return fail("greeting", err)
	}
	defer client.Close()
	if !c.UseTLS {
		local := c.Host == "localhost" || net.ParseIP(c.Host).IsLoopback()
		if c.UseStartTLS || c.Username != "" || !local {
			if ok, _ := client.Extension("STARTTLS"); !ok {
				return fail("STARTTLS required", nil)
			}
			if err = client.StartTLS(s.tls); err != nil {
				return fail("STARTTLS", err)
			}
		}
	}
	if c.Username != "" {
		var auth smtp.Auth = smtp.PlainAuth("", c.Username, c.Password, c.Host)
		if s.accessToken != nil {
			token, err := s.accessToken(ctx)
			if err != nil || !validCredential(token) || strings.Contains(token, "\x01") {
				return fail("OAuth", err)
			}
			auth = oauthSMTP{username: c.Username, token: token}
		}
		if err = client.Auth(auth); err != nil {
			return fail("authentication", err)
		}
	}
	if err = client.Mail(e.from.Address); err != nil {
		return fail("sender", err)
	}
	for _, recipients := range [][]*mail.Address{e.to, e.cc, e.bcc} {
		for _, a := range recipients {
			if err = client.Rcpt(a.Address); err != nil {
				return fail("recipient", err)
			}
		}
	}
	body, err := client.Data()
	if err != nil {
		return fail("data", err)
	}
	if _, err = body.Write(e.mime(false)); err != nil {
		return fail("body", err)
	}
	if err = body.Close(); err != nil {
		return fail("acceptance", err)
	}
	// A failure to acknowledge QUIT cannot undo an accepted DATA transaction.
	_ = client.Quit()
	return nil
}
