// Package notify provides multi-channel user notifications (Laravel Notifications equivalent),
// dispatching a single notification across Mail, In-App Database Inbox, Slack/Discord Webhooks,
// and Realtime WebSocket channels simultaneously.
package notify

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mail"
)

// Target identifies who should receive a notification across channels.
type Target struct {
	UserID     string `json:"user_id,omitempty"`
	Email      string `json:"email,omitempty"`
	WebhookURL string `json:"webhook_url,omitempty"`
	Room       string `json:"room,omitempty"` // WSGateway room (defaults to "user:<UserID>")
}

// Notification represents a multi-channel notification payload.
type Notification struct {
	Type     string         `json:"type"`
	Title    string         `json:"title"`
	Body     string         `json:"body"`
	HTML     string         `json:"html,omitempty"`
	Channels []string       `json:"channels"` // e.g. []string{"mail", "database", "webhook", "realtime"}
	Data     map[string]any `json:"data,omitempty"`
}

// Channel delivers a Notification over a specific transport.
type Channel interface {
	Name() string
	Send(ctx context.Context, target Target, n Notification) error
}

// Dispatcher fans out a Notification across all requested Channels concurrently.
type Dispatcher struct {
	mu       sync.RWMutex
	channels map[string]Channel
}

// NewDispatcher creates a multi-channel notification Dispatcher.
func NewDispatcher(channels ...Channel) *Dispatcher {
	d := &Dispatcher{channels: make(map[string]Channel, len(channels))}
	for _, ch := range channels {
		d.Register(ch)
	}
	return d
}

// Register adds a Channel to the Dispatcher.
func (d *Dispatcher) Register(ch Channel) *Dispatcher {
	if ch != nil && ch.Name() != "" {
		d.mu.Lock()
		d.channels[ch.Name()] = ch
		d.mu.Unlock()
	}
	return d
}

// Send dispatches n to target across every channel listed in n.Channels concurrently.
func (d *Dispatcher) Send(ctx context.Context, target Target, n Notification) error {
	if len(n.Channels) == 0 {
		return errors.New("notify: at least one channel is required")
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, name := range n.Channels {
		d.mu.RLock()
		ch, ok := d.channels[name]
		d.mu.RUnlock()
		if !ok {
			mu.Lock()
			errs = append(errs, fmt.Errorf("notify: unknown channel %q", name))
			mu.Unlock()
			continue
		}
		wg.Add(1)
		go func(c Channel) {
			defer wg.Done()
			if err := c.Send(ctx, target, n); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("notify [%s]: %w", c.Name(), err))
				mu.Unlock()
			}
		}(ch)
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Module creates a global Forest NotifyModule providing *Dispatcher into DI.
func Module(disp *Dispatcher) *forest.Module {
	if disp == nil {
		disp = NewDispatcher()
	}
	return forest.NewModule("notify").
		Global().
		Providers(forest.Value(disp))
}

/* ───────────────────────── Built-In Channels ───────────────────────── */

// MailChannel delivers notifications over Forest's mail.Mailer ("mail").
type MailChannel struct {
	mailer *mail.Mailer
}

func NewMailChannel(m *mail.Mailer) *MailChannel { return &MailChannel{mailer: m} }
func (c *MailChannel) Name() string              { return "mail" }
func (c *MailChannel) Send(ctx context.Context, target Target, n Notification) error {
	if target.Email == "" {
		return errors.New("target email is empty")
	}
	return c.mailer.Send(ctx, mail.Message{
		To:      []string{target.Email},
		Subject: n.Title,
		Text:    n.Body,
		HTML:    n.HTML,
	})
}

// InboxItem represents a persisted in-app database notification.
type InboxItem struct {
	ID        string         `json:"id"`
	UserID    string         `json:"user_id"`
	Type      string         `json:"type"`
	Title     string         `json:"title"`
	Body      string         `json:"body"`
	Data      map[string]any `json:"data,omitempty"`
	ReadAt    *time.Time     `json:"read_at,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
}

// InboxStore persists in-app notifications.
type InboxStore interface {
	Save(ctx context.Context, item InboxItem) error
	List(ctx context.Context, userID string) ([]InboxItem, error)
	MarkRead(ctx context.Context, userID, id string) error
	UnreadCount(ctx context.Context, userID string) (int, error)
}

// MemoryInboxStore is a concurrency-safe in-memory InboxStore.
type MemoryInboxStore struct {
	mu    sync.RWMutex
	items map[string][]InboxItem
}

func NewMemoryInboxStore() *MemoryInboxStore {
	return &MemoryInboxStore{items: make(map[string][]InboxItem)}
}

func (s *MemoryInboxStore) Save(_ context.Context, item InboxItem) error {
	s.mu.Lock()
	s.items[item.UserID] = append(s.items[item.UserID], item)
	s.mu.Unlock()
	return nil
}

func (s *MemoryInboxStore) List(_ context.Context, userID string) ([]InboxItem, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	src := s.items[userID]
	out := make([]InboxItem, len(src))
	copy(out, src)
	return out, nil
}

func (s *MemoryInboxStore) MarkRead(_ context.Context, userID, id string) error {
	now := time.Now().UTC()
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.items[userID]
	for i := range list {
		if list[i].ID == id {
			list[i].ReadAt = &now
			break
		}
	}
	return nil
}

func (s *MemoryInboxStore) UnreadCount(_ context.Context, userID string) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, it := range s.items[userID] {
		if it.ReadAt == nil {
			n++
		}
	}
	return n, nil
}

// DatabaseChannel saves notifications into an InboxStore ("database").
type DatabaseChannel struct {
	store InboxStore
}

func NewDatabaseChannel(store InboxStore) *DatabaseChannel {
	if store == nil {
		store = NewMemoryInboxStore()
	}
	return &DatabaseChannel{store: store}
}
func (c *DatabaseChannel) Name() string { return "database" }
func (c *DatabaseChannel) Send(ctx context.Context, target Target, n Notification) error {
	if target.UserID == "" {
		return errors.New("target user_id is empty")
	}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	return c.store.Save(ctx, InboxItem{
		ID:        "ntf_" + hex.EncodeToString(rnd[:]),
		UserID:    target.UserID,
		Type:      n.Type,
		Title:     n.Title,
		Body:      n.Body,
		Data:      n.Data,
		CreatedAt: time.Now().UTC(),
	})
}

// WebhookChannel posts JSON notifications to Slack, Discord, or custom webhooks ("webhook").
type WebhookChannel struct {
	defaultURL string
	client     *http.Client
}

func NewWebhookChannel(defaultURL ...string) *WebhookChannel {
	u := ""
	if len(defaultURL) > 0 {
		u = defaultURL[0]
	}
	return &WebhookChannel{
		defaultURL: u,
		client:     &http.Client{Timeout: 10 * time.Second},
	}
}
func (c *WebhookChannel) Name() string { return "webhook" }
func (c *WebhookChannel) Send(ctx context.Context, target Target, n Notification) error {
	dest := target.WebhookURL
	if dest == "" {
		dest = c.defaultURL
	}
	if dest == "" {
		return errors.New("webhook URL is empty")
	}
	text := n.Title
	if n.Body != "" {
		text += ": " + n.Body
	}
	body, _ := json.Marshal(map[string]any{
		"type":    n.Type,
		"title":   n.Title,
		"body":    n.Body,
		"text":    text, // Slack compatible
		"content": text, // Discord compatible
		"data":    n.Data,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, dest, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	return nil
}

// RealtimeChannel pushes live notifications through a forest.WSGateway room ("realtime").
type RealtimeChannel struct {
	gw *forest.WSGateway
}

func NewRealtimeChannel(gw *forest.WSGateway) *RealtimeChannel { return &RealtimeChannel{gw: gw} }
func (c *RealtimeChannel) Name() string                        { return "realtime" }
func (c *RealtimeChannel) Send(_ context.Context, target Target, n Notification) error {
	if c.gw == nil {
		return errors.New("WSGateway is nil")
	}
	room := target.Room
	if room == "" && target.UserID != "" {
		room = "user:" + target.UserID
	}
	if room == "" {
		c.gw.Broadcast("notification", n)
		return nil
	}
	c.gw.To(room).Emit("notification", n)
	return nil
}
