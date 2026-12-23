package notify_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mail"
	"github.com/nuulabhq/goforest/notify"
)

func TestMultiChannelNotificationDispatcher(t *testing.T) {
	ctx := t.Context()

	fakeMail := mail.NewFakeDriver()
	mailer := mail.New(fakeMail, "alerts@forest.dev")
	inbox := notify.NewMemoryInboxStore()
	gw := forest.NewWSGateway()

	var webhookHits atomic.Int32
	var lastText string
	hookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		lastText, _ = body["text"].(string)
		webhookHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer hookSrv.Close()

	disp := notify.NewDispatcher(
		notify.NewMailChannel(mailer),
		notify.NewDatabaseChannel(inbox),
		notify.NewWebhookChannel(),
		notify.NewRealtimeChannel(gw),
	)

	err := disp.Send(ctx, notify.Target{
		UserID:     "u_42",
		Email:      "u42@forest.dev",
		WebhookURL: hookSrv.URL,
	}, notify.Notification{
		Type:     "invoice.paid",
		Title:    "Invoice Paid",
		Body:     "Invoice #99 has been paid.",
		Channels: []string{"mail", "database", "webhook", "realtime"},
		Data:     map[string]any{"invoice_id": 99},
	})
	if err != nil {
		t.Fatalf("Dispatcher.Send: %v", err)
	}

	if !fakeMail.HasSentTo("u42@forest.dev", "Invoice Paid") {
		t.Fatalf("expected mail notification")
	}
	if webhookHits.Load() != 1 || lastText != "Invoice Paid: Invoice #99 has been paid." {
		t.Fatalf("expected webhook hit, got hits=%d text=%q", webhookHits.Load(), lastText)
	}
	items, _ := inbox.List(ctx, "u_42")
	unread, _ := inbox.UnreadCount(ctx, "u_42")
	if len(items) != 1 || unread != 1 {
		t.Fatalf("expected 1 unread inbox item, got len=%d unread=%d", len(items), unread)
	}
	if err := inbox.MarkRead(ctx, "u_42", items[0].ID); err != nil {
		t.Fatalf("MarkRead: %v", err)
	}
	if unread2, _ := inbox.UnreadCount(ctx, "u_42"); unread2 != 0 {
		t.Fatalf("expected 0 unread after MarkRead, got %d", unread2)
	}
}
