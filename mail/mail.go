// Package mail sends transactional email over SMTP and provider APIs. It
// supports templates, background queue delivery and in-memory testing.
package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"strings"
	"sync"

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
