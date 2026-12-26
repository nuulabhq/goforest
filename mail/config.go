package mail

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/credentials"
)

// Keep passwords, tokens, and credential sources out of fmt and slog output.
// Use explicit constants so even invalid or untrusted settings stay private.
func (HTTPConfig) String() string         { return "mail.HTTPConfig{redacted}" }
func (c HTTPConfig) GoString() string     { return c.String() }
func (c HTTPConfig) LogValue() slog.Value { return slog.StringValue(c.String()) }
func (SMTPConfig) String() string         { return "mail.SMTPConfig{redacted}" }
func (c SMTPConfig) GoString() string     { return c.String() }
func (c SMTPConfig) LogValue() slog.Value { return slog.StringValue(c.String()) }
func (HTTPDriver) String() string         { return "mail.HTTPDriver{redacted}" }
func (d HTTPDriver) GoString() string     { return d.String() }
func (SMTPDriver) String() string         { return "mail.SMTPDriver{redacted}" }
func (d SMTPDriver) GoString() string     { return d.String() }

// FromEnv builds a real mailer from FOREST_MAIL_PROVIDER, FOREST_MAIL_FROM,
// and credentials specific to the selected provider. It sends no messages,
// never selects the fake driver, and rejects incomplete configuration.
func FromEnv() (*Mailer, error) {
	return fromEnv(os.Getenv)
}

func fromEnv(get func(string) string) (*Mailer, error) {
	provider := strings.ToLower(strings.TrimSpace(get("FOREST_MAIL_PROVIDER")))
	from := strings.TrimSpace(get("FOREST_MAIL_FROM"))
	if _, err := address(from); err != nil {
		return nil, errors.New("mail: set FOREST_MAIL_FROM to a valid sender address")
	}
	timeout := 15 * time.Second
	if raw := get("FOREST_MAIL_TIMEOUT"); raw != "" {
		var err error
		if timeout, err = time.ParseDuration(raw); err != nil || timeout <= 0 {
			return nil, errors.New("mail: FOREST_MAIL_TIMEOUT must be a positive duration such as 15s")
		}
	}
	if provider == "smtp" || provider == "gmail" || provider == "microsoft365" {
		d, err := smtpFromEnv(get, provider, timeout)
		if err != nil {
			return nil, err
		}
		return New(d, from), nil
	}
	cfg := HTTPConfig{Provider: provider, Timeout: timeout}
	var keyName string
	switch provider {
	case "resend":
		keyName = "RESEND_API_KEY"
	case "mailgun":
		keyName = "MAILGUN_API_KEY"
		cfg.Domain = get("MAILGUN_DOMAIN")
		cfg.Region = get("MAILGUN_REGION")
	case "sendgrid":
		keyName = "SENDGRID_API_KEY"
		cfg.Region = get("SENDGRID_REGION")
	case "postmark":
		keyName = "POSTMARK_SERVER_TOKEN"
	case "brevo":
		keyName = "BREVO_API_KEY"
	case "mailjet":
		keyName = "MAILJET_API_KEY"
		cfg.Secret = get("MAILJET_SECRET_KEY")
		cfg.Region = get("MAILJET_REGION")
	case "sparkpost":
		keyName = "SPARKPOST_API_KEY"
		cfg.Region = get("SPARKPOST_REGION")
	case "mailersend":
		keyName = "MAILERSEND_API_KEY"
	case "smtp2go":
		keyName = "SMTP2GO_API_KEY"
	case "zeptomail":
		keyName = "ZEPTOMAIL_SEND_TOKEN"
		cfg.Region = get("ZEPTOMAIL_REGION")
	case "mandrill":
		keyName = "MANDRILL_API_KEY"
	case "loops":
		keyName = "LOOPS_API_KEY"
		cfg.TemplateID = get("LOOPS_TRANSACTIONAL_ID")
	case "gmail-api":
		keyName = "GMAIL_ACCESS_TOKEN"
	case "microsoft-graph":
		keyName = "MICROSOFT_GRAPH_ACCESS_TOKEN"
		cfg.Mailbox = get("MICROSOFT_GRAPH_MAILBOX")
	case "ses":
		cfg.Region = get("AWS_REGION")
		if cfg.Region == "" {
			cfg.Region = get("AWS_DEFAULT_REGION")
		}
		id, secret := get("AWS_ACCESS_KEY_ID"), get("AWS_SECRET_ACCESS_KEY")
		if !validCredential(id) || !validCredential(secret) {
			return nil, errors.New("mail: SES requires AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY")
		}
		cfg.Credentials = credentials.NewStaticCredentialsProvider(id, secret, get("AWS_SESSION_TOKEN"))
	default:
		return nil, errors.New("mail: set FOREST_MAIL_PROVIDER to a supported mail provider")
	}
	if keyName != "" {
		cfg.APIKey = get(keyName)
		if !validCredential(cfg.APIKey) {
			return nil, fmt.Errorf("mail: %s is required", keyName)
		}
	}
	d, err := NewHTTPDriver(cfg)
	if err != nil {
		return nil, err
	}
	return New(d, from), nil
}

func smtpFromEnv(get func(string) string, provider string, timeout time.Duration) (*SMTPDriver, error) {
	c := SMTPConfig{Host: get("SMTP_HOST"), Username: get("SMTP_USERNAME"), Password: get("SMTP_PASSWORD"), Timeout: timeout}
	switch provider {
	case "gmail":
		c.Host = "smtp.gmail.com"
	case "microsoft365":
		c.Host = "smtp.office365.com"
	}
	if !validHost(c.Host) {
		return nil, errors.New("mail: a valid SMTP_HOST is required")
	}
	if port := get("SMTP_PORT"); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, errors.New("mail: invalid SMTP_PORT")
		}
		c.Port = n
	}
	switch strings.ToLower(get("SMTP_SECURITY")) {
	case "":
		c.UseTLS = c.Port == 465
	case "tls":
		c.UseTLS = true
	case "starttls":
		c.UseTLS = false
	default:
		return nil, errors.New("mail: SMTP_SECURITY must be starttls or tls")
	}
	if c.UseTLS && c.Port == 0 {
		c.Port = 465
	}
	c.UseStartTLS = !c.UseTLS
	if provider == "microsoft365" && c.UseTLS {
		return nil, errors.New("mail: Microsoft 365 requires STARTTLS")
	}
	access := get("SMTP_ACCESS_TOKEN")
	if c.Username == "" && (provider != "smtp" || c.Password != "" || access != "") {
		return nil, errors.New("mail: SMTP_USERNAME is required")
	}
	if !clean(c.Username) {
		return nil, errors.New("mail: invalid SMTP_USERNAME")
	}
	if access != "" {
		if c.Password != "" || !validCredential(access) {
			return nil, errors.New("mail: supply only one valid SMTP password or access token")
		}
		return NewOAuthSMTPDriver(c, func(context.Context) (string, error) { return access, nil })
	}
	if provider == "microsoft365" {
		return nil, errors.New("mail: configure SMTP_ACCESS_TOKEN for Microsoft 365")
	}
	if c.Username != "" && !validCredential(c.Password) {
		return nil, errors.New("mail: SMTP_PASSWORD or SMTP_ACCESS_TOKEN required")
	}
	return NewSMTPDriver(c), nil
}
