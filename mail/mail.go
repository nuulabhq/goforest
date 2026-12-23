// Package mail provides transactional email sending (Laravel Mailables equivalent)
// with pure-Go SMTP, Resend HTTP API, html/template rendering, async queue dispatch,
// and an in-memory FakeDriver for testing.
package mail

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/smtp"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/queue"
)

// Attachment represents a file attached to an outgoing email.
type Attachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type,omitempty"`
	Data        []byte `json:"data"`
}

// Message describes an outgoing transactional email.
type Message struct {
	From        string            `json:"from,omitempty"`
	To          []string          `json:"to"`
	CC          []string          `json:"cc,omitempty"`
	BCC         []string          `json:"bcc,omitempty"`
	ReplyTo     string            `json:"reply_to,omitempty"`
	Subject     string            `json:"subject"`
	Text        string            `json:"text,omitempty"`
	HTML        string            `json:"html,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Attachments []Attachment      `json:"attachments,omitempty"`
}

// Driver sends a rendered email Message through a concrete transport.
type Driver interface {
	Send(ctx context.Context, msg Message) error
}

// Mailer wraps a Driver with default From address, template rendering, and queue integration.
type Mailer struct {
	driver      Driver
	defaultFrom string
}

// New constructs a Mailer with the given Driver and optional default From address.
func New(driver Driver, defaultFrom ...string) *Mailer {
	if driver == nil {
		driver = NewFakeDriver()
	}
	from := ""
	if len(defaultFrom) > 0 {
		from = defaultFrom[0]
	}
	return &Mailer{driver: driver, defaultFrom: from}
}

// Send delivers msg immediately through the configured Driver.
func (m *Mailer) Send(ctx context.Context, msg Message) error {
	if msg.From == "" {
		msg.From = m.defaultFrom
	}
	if msg.From == "" {
		return errors.New("mail: From address is required")
	}
	if len(msg.To) == 0 {
		return errors.New("mail: at least one To recipient is required")
	}
	return m.driver.Send(ctx, msg)
}

// SendTemplate renders an html/template from fsys into msg.HTML and sends msg.
func (m *Mailer) SendTemplate(ctx context.Context, fsys fs.FS, pattern, tmplName string, data any, msg Message) error {
	t, err := template.ParseFS(fsys, pattern)
	if err != nil {
		return fmt.Errorf("mail: parse template: %w", err)
	}
	var buf bytes.Buffer
	if tmplName != "" {
		err = t.ExecuteTemplate(&buf, tmplName, data)
	} else {
		err = t.Execute(&buf, data)
	}
	if err != nil {
		return fmt.Errorf("mail: render template: %w", err)
	}
	msg.HTML = buf.String()
	return m.Send(ctx, msg)
}

// QueueJobType is the Forest queue job type used for background email delivery.
const QueueJobType = "forest.mail.send"

// SendQueued enqueues msg onto q for asynchronous delivery by a background worker.
func (m *Mailer) SendQueued(ctx context.Context, q queue.Queue, msg Message) error {
	if q == nil {
		return m.Send(ctx, msg)
	}
	if msg.From == "" {
		msg.From = m.defaultFrom
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return q.Enqueue(ctx, &queue.Job{
		Type:    QueueJobType,
		Payload: payload,
	})
}

// QueueHandler returns a queue.HandlerFunc that delivers queued mail jobs via this Mailer.
func (m *Mailer) QueueHandler() func(ctx context.Context, job *queue.Job) error {
	return func(ctx context.Context, job *queue.Job) error {
		var msg Message
		if err := json.Unmarshal(job.Payload, &msg); err != nil {
			return err
		}
		return m.Send(ctx, msg)
	}
}

// Module creates a global Forest MailModule providing *Mailer into DI.
func Module(mailer *Mailer) *forest.Module {
	if mailer == nil {
		mailer = New(NewFakeDriver(), "noreply@forest.local")
	}
	return forest.NewModule("mail").
		Global().
		Providers(forest.Value(mailer))
}

/* ───────────────────────── FakeDriver (Testing & Dev) ───────────────────────── */

// FakeDriver captures sent emails in memory for assertions in unit/E2E tests.
type FakeDriver struct {
	mu   sync.RWMutex
	sent []Message
}

// NewFakeDriver constructs an in-memory FakeDriver.
func NewFakeDriver() *FakeDriver { return &FakeDriver{} }

func (f *FakeDriver) Send(_ context.Context, msg Message) error {
	f.mu.Lock()
	f.sent = append(f.sent, msg)
	f.mu.Unlock()
	return nil
}

// Sent returns a snapshot of all messages sent through this FakeDriver.
func (f *FakeDriver) Sent() []Message {
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := make([]Message, len(f.sent))
	copy(out, f.sent)
	return out
}

// HasSentTo reports whether any sent email targeted recipient (with optional subject substring).
func (f *FakeDriver) HasSentTo(recipient string, subjectContains ...string) bool {
	f.mu.RLock()
	defer f.mu.RUnlock()
	for _, msg := range f.sent {
		matchedTo := false
		for _, to := range msg.To {
			if strings.EqualFold(to, recipient) {
				matchedTo = true
				break
			}
		}
		if !matchedTo {
			continue
		}
		if len(subjectContains) == 0 || strings.Contains(msg.Subject, subjectContains[0]) {
			return true
		}
	}
	return false
}

// Reset clears captured messages.
func (f *FakeDriver) Reset() {
	f.mu.Lock()
	f.sent = nil
	f.mu.Unlock()
}

/* ───────────────────────── SMTPDriver (Pure Go stdlib) ───────────────────────── */

// SMTPConfig configures the pure-Go SMTP Driver.
type SMTPConfig struct {
	Host        string
	Port        int // default 587
	Username    string
	Password    string
	UseTLS      bool // implicit TLS (port 465)
	UseStartTLS bool // STARTTLS upgrade (default true on non-465)
	Timeout     time.Duration
}

// SMTPDriver sends MIME emails via net/smtp with STARTTLS/TLS and attachments.
type SMTPDriver struct {
	cfg SMTPConfig
}

// NewSMTPDriver constructs an SMTPDriver.
func NewSMTPDriver(cfg SMTPConfig) *SMTPDriver {
	if cfg.Port == 0 {
		cfg.Port = 587
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 15 * time.Second
	}
	return &SMTPDriver{cfg: cfg}
}

func (s *SMTPDriver) Send(ctx context.Context, msg Message) error {
	addr := fmt.Sprintf("%s:%d", s.cfg.Host, s.cfg.Port)
	dialer := &net.Dialer{Timeout: s.cfg.Timeout}

	var conn net.Conn
	var err error
	if s.cfg.UseTLS {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{ServerName: s.cfg.Host, MinVersion: tls.VersionTLS12})
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("mail: smtp dial %s: %w", addr, err)
	}

	c, err := smtp.NewClient(conn, s.cfg.Host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("mail: smtp client: %w", err)
	}
	defer c.Close()

	if !s.cfg.UseTLS && s.cfg.UseStartTLS {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(&tls.Config{ServerName: s.cfg.Host, MinVersion: tls.VersionTLS12}); err != nil {
				return fmt.Errorf("mail: smtp starttls: %w", err)
			}
		}
	}
	if s.cfg.Username != "" {
		auth := smtp.PlainAuth("", s.cfg.Username, s.cfg.Password, s.cfg.Host)
		if err := c.Auth(auth); err != nil {
			return fmt.Errorf("mail: smtp auth: %w", err)
		}
	}
	if err := c.Mail(msg.From); err != nil {
		return err
	}
	allRecipients := make([]string, 0, len(msg.To)+len(msg.CC)+len(msg.BCC))
	allRecipients = append(allRecipients, msg.To...)
	allRecipients = append(allRecipients, msg.CC...)
	allRecipients = append(allRecipients, msg.BCC...)
	for _, rcpt := range allRecipients {
		if err := c.Rcpt(rcpt); err != nil {
			return err
		}
	}
	wc, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := wc.Write(BuildMIME(msg)); err != nil {
		_ = wc.Close()
		return err
	}
	if err := wc.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// BuildMIME renders msg into an RFC 5322 / MIME byte payload (supporting text, HTML, and attachments).
func BuildMIME(msg Message) []byte {
	var b bytes.Buffer
	writeHdr := func(k, v string) {
		v = strings.ReplaceAll(strings.ReplaceAll(v, "\r", ""), "\n", "")
		fmt.Fprintf(&b, "%s: %s\r\n", k, v)
	}
	writeHdr("From", msg.From)
	writeHdr("To", strings.Join(msg.To, ", "))
	if len(msg.CC) > 0 {
		writeHdr("Cc", strings.Join(msg.CC, ", "))
	}
	if msg.ReplyTo != "" {
		writeHdr("Reply-To", msg.ReplyTo)
	}
	writeHdr("Subject", msg.Subject)
	writeHdr("MIME-Version", "1.0")
	for k, v := range msg.Headers {
		writeHdr(k, v)
	}

	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	boundary := "forest_" + hex.EncodeToString(rnd[:])

	if len(msg.Attachments) == 0 && msg.HTML == "" {
		writeHdr("Content-Type", "text/plain; charset=utf-8")
		b.WriteString("\r\n")
		b.WriteString(msg.Text)
		return b.Bytes()
	}
	if len(msg.Attachments) == 0 && msg.Text == "" {
		writeHdr("Content-Type", "text/html; charset=utf-8")
		b.WriteString("\r\n")
		b.WriteString(msg.HTML)
		return b.Bytes()
	}

	subType := "mixed"
	if len(msg.Attachments) == 0 {
		subType = "alternative"
	}
	writeHdr("Content-Type", fmt.Sprintf(`multipart/%s; boundary="%s"`, subType, boundary))
	b.WriteString("\r\n")

	if msg.Text != "" {
		fmt.Fprintf(&b, "--%s\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n%s\r\n", boundary, msg.Text)
	}
	if msg.HTML != "" {
		fmt.Fprintf(&b, "--%s\r\nContent-Type: text/html; charset=utf-8\r\n\r\n%s\r\n", boundary, msg.HTML)
	}
	for _, att := range msg.Attachments {
		ct := att.ContentType
		if ct == "" {
			ct = "application/octet-stream"
		}
		fmt.Fprintf(&b, "--%s\r\nContent-Type: %s; name=%q\r\nContent-Transfer-Encoding: base64\r\nContent-Disposition: attachment; filename=%q\r\n\r\n%s\r\n",
			boundary, ct, att.Filename, att.Filename, base64.StdEncoding.EncodeToString(att.Data))
	}
	fmt.Fprintf(&b, "--%s--\r\n", boundary)
	return b.Bytes()
}

/* ───────────────────────── ResendDriver (HTTP API) ───────────────────────── */

// ResendDriver sends transactional emails through the Resend HTTP API (or compatible endpoint).
type ResendDriver struct {
	apiKey   string
	endpoint string
	client   *http.Client
}

// NewResendDriver constructs a Resend HTTP API mail Driver.
func NewResendDriver(apiKey string, endpoint ...string) *ResendDriver {
	ep := "https://api.resend.com/emails"
	if len(endpoint) > 0 && endpoint[0] != "" {
		ep = endpoint[0]
	}
	return &ResendDriver{
		apiKey:   apiKey,
		endpoint: ep,
		client:   &http.Client{Timeout: 15 * time.Second},
	}
}

func (r *ResendDriver) Send(ctx context.Context, msg Message) error {
	payload := map[string]any{
		"from":    msg.From,
		"to":      msg.To,
		"subject": msg.Subject,
	}
	if len(msg.CC) > 0 {
		payload["cc"] = msg.CC
	}
	if len(msg.BCC) > 0 {
		payload["bcc"] = msg.BCC
	}
	if msg.ReplyTo != "" {
		payload["reply_to"] = msg.ReplyTo
	}
	if msg.Text != "" {
		payload["text"] = msg.Text
	}
	if msg.HTML != "" {
		payload["html"] = msg.HTML
	}
	if len(msg.Attachments) > 0 {
		atts := make([]map[string]string, len(msg.Attachments))
		for i, a := range msg.Attachments {
			atts[i] = map[string]string{
				"filename": a.Filename,
				"content":  base64.StdEncoding.EncodeToString(a.Data),
			}
		}
		payload["attachments"] = atts
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+r.apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("mail: resend HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
