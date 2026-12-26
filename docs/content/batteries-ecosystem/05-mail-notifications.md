# Mail and notifications

Send a trail closure notice to an inbox and a test mailbox, then recover a failed delivery without duplicating the successful one.

## Choose the unit of delivery

A visitor follows the Cedar Loop. When it closes, the app should create an unread inbox item and send an email. These deliveries can succeed independently. Give the closure an event identifier and track delivery per visitor and channel so an email retry can leave a successful inbox item alone.

Use [mail.Mailer](/reference/mail#Mailer) for a single email when you need full message controls such as templates or attachments. Use [notify.Dispatcher](/reference/notify#Dispatcher) when one notification should reach a selected set of destinations. Its mail channel adapts the notification title and body to a mail message.

## Dispatch one channel at a time

A ranger wants a visitor’s inbox to update immediately while email delivery can be retried. Register both channels once at startup. Give a worker the event ID and the particular channel it owns.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest/mail"
	"github.com/nuulabhq/goforest/notify"
)

func Notices(mailer *mail.Mailer, inbox notify.InboxStore) *notify.Dispatcher {
	return notify.NewDispatcher(
		notify.NewDatabaseChannel(inbox),
		notify.NewMailChannel(mailer),
	)
}

func Deliver(ctx context.Context, d *notify.Dispatcher, to notify.Target, eventID, channel string) error {
	return d.Send(ctx, to, notify.Notification{
		Type: "trail.closed", Title: "Cedar Loop closed",
		Body: "Use the marked detour.",
		Channels: []string{channel},
		Data: map[string]any{"event_id": eventID},
	})
}
```

Use `"database"` for the inbox job and `"mail"` for the email job. Here is a local mail run that never contacts an SMTP server.

```go
driver := mail.NewFakeDriver()
d := Notices(mail.New(driver, "trails@example.test"), notify.NewMemoryInboxStore())
to := notify.Target{UserID: "visitor-7", Email: "hiker@example.test"}
err := Deliver(ctx, d, to, "closure-42", "mail")
```

On success, `driver.Sent()` contains one message. The event ID is metadata. To prevent duplicate sends across worker retries, record delivery by event, recipient and channel and check that record before retrying. An ambiguous timeout after provider acceptance may still need reconciliation.

## Reproduce partial delivery offline

Save the following in `alerts_test.go` and run `go test -race -run '^TestClosureNotice$' -v`. A missing email address forces a predictable failure. The test proves that the inbox still received the message and then uses a narrower retry.

```go
package example_test

import (
	"context"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/mail"
	"github.com/nuulabhq/goforest/notify"
)

func TestClosureNotice(t *testing.T) {
	ctx := context.Background()
	fake := mail.NewFakeDriver()
	mailer := mail.New(fake, "trails@example.test")
	inbox := notify.NewMemoryInboxStore()
	dispatcher := notify.NewDispatcher(
		notify.NewMailChannel(mailer),
		notify.NewDatabaseChannel(inbox),
	)
	visitor := notify.Target{UserID: "visitor-7"}
	alert := notify.Notification{
		Type:     "trail.closed",
		Title:    "Cedar Loop closed",
		Body:     "Use the marked detour.",
		Channels: []string{"database", "mail"},
		Data:     map[string]any{"event_id": "closure-42"},
	}

	err := dispatcher.Send(ctx, visitor, alert)
	if err == nil || !strings.Contains(err.Error(), "target email is empty") {
		t.Fatalf("expected a mail error, got %v", err)
	}
	unread, err := inbox.UnreadCount(ctx, visitor.UserID)
	if err != nil || unread != 1 || len(fake.Sent()) != 0 {
		t.Fatalf("unread=%d mail=%d err=%v", unread, len(fake.Sent()), err)
	}

	visitor.Email = "hiker@example.test"
	alert.Channels = []string{"mail"}
	if err := dispatcher.Send(ctx, visitor, alert); err != nil {
		t.Fatal(err)
	}
	if !fake.HasSentTo(visitor.Email, alert.Title) || len(fake.Sent()) != 1 {
		t.Fatal("expected one email")
	}
	items, err := inbox.List(ctx, visitor.UserID)
	if err != nil || len(items) != 1 {
		t.Fatalf("unexpected inbox %+v err=%v", items, err)
	}
	if err := inbox.MarkRead(ctx, visitor.UserID, items[0].ID); err != nil {
		t.Fatal(err)
	}
	if unread, err := inbox.UnreadCount(ctx, visitor.UserID); err != nil || unread != 0 {
		t.Fatalf("unread=%d err=%v", unread, err)
	}
}
```

The first dispatch finishes with one unread item and no mail. The second sends exactly one message. If you remove the reassignment to `alert.Channels`, the test should detect a second inbox item. The event ID is application metadata. The in-memory store generates a new notification ID on each save.

## Decide which channels to register

| Channel name | Constructor | Required setup |
| --- | --- | --- |
| `mail` | [NewMailChannel](/reference/notify#NewMailChannel) | A configured mailer, sender and target email address. |
| `database` | [NewDatabaseChannel](/reference/notify#NewDatabaseChannel) | A target user ID and an inbox store. A nil store selects an in-memory inbox. |
| `webhook` | [NewWebhookChannel](/reference/notify#NewWebhookChannel) | A configured destination or an approved target URL. |
| `realtime` | [NewRealtimeChannel](/reference/notify#NewRealtimeChannel) | A WebSocket gateway and the intended recipient. |

[Dispatcher.Send](/reference/notify#Dispatcher.Send) starts matching channels concurrently, waits for them and joins their errors. A missing channel name returns an error while other requested channels can still run. An empty channel list returns `notify: at least one channel is required`. Pass each destination once and avoid mutating shared payloads while delivery is active.

## Render transactional email

[mail.New](/reference/mail#New) accepts a driver and optional default sender. A nil driver selects the fake, which captures mail locally. In Forest v0.7.0, [configure a server-side provider](/docs/sdks/email-providers) with `mail.FromEnv()`. You can also pass an explicit [SMTP driver](/reference/mail#NewSMTPDriver) or [Resend driver](/reference/mail#NewResendDriver) when delivery is intended. Check sender and recipient configuration if you see `mail: From address is required` or `mail: at least one To recipient is required`.

For a branded receipt, [SendTemplate](/reference/mail#Mailer.SendTemplate) accepts a filesystem, a template pattern, an optional named template, the render data and a message. The rendered output fills `HTML`. Supply a text version in the message and test both representations through [FakeDriver.Sent](/reference/mail#FakeDriver.Sent). Localize the subject and text before delivery using [translation bundles](/docs/batteries-ecosystem/i18n).

## Move delivery to a worker

[SendQueued](/reference/mail#Mailer.SendQueued) enqueues a serialized message under `forest.mail.send`. Register [QueueHandler](/reference/mail#Mailer.QueueHandler) for that job type in the worker. Passing a nil queue sends immediately. With a real queue, distinguish acceptance from delivery in logs and metrics. Store a stable delivery identifier if the worker might receive the same job twice.

For verification, magic links and password reset, use [encrypted account mail](/docs/sdks/account-mail) to keep one-time credentials out of ordinary job payloads.

See [TimberDesk](/examples/timberdesk) for mail and notification wiring. The repository tests exercise templating, MIME, queues and dispatch with local fixtures.

```bash
go test -count=1 -v ./mail ./notify -run '^Test(MailFakeTemplateMIMEQueueAndResend|MultiChannelNotificationDispatcher)$'
```
