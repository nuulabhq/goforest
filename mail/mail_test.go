package mail_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nuulabhq/goforest/mail"
	"github.com/nuulabhq/goforest/queue"
)

func TestMailFakeTemplateMIMEQueueAndResend(t *testing.T) {
	ctx := t.Context()

	// 1. FakeDriver + SendTemplate
	fake := mail.NewFakeDriver()
	m := mail.New(fake, "noreply@forest.dev")
	tmplFS := fstest.MapFS{
		"welcome.html": &fstest.MapFile{Data: []byte(`<h1>Welcome {{.Name}}!</h1>`)},
	}
	if err := m.SendTemplate(ctx, tmplFS, "welcome.html", "", map[string]string{"Name": "Gopher"}, mail.Message{
		To:      []string{"gopher@forest.dev"},
		Subject: "Timber!",
	}); err != nil {
		t.Fatalf("SendTemplate: %v", err)
	}
	if !fake.HasSentTo("gopher@forest.dev", "Timber") || !strings.Contains(fake.Sent()[0].HTML, "<h1>Welcome Gopher!</h1>") {
		t.Fatalf("unexpected FakeDriver capture: %+v", fake.Sent())
	}

	// 2. BuildMIME with HTML + Text + Attachment
	rawMIME := string(mail.BuildMIME(mail.Message{
		From:    "a@forest.dev",
		To:      []string{"b@forest.dev"},
		Subject: "Report",
		Text:    "See attached",
		HTML:    "<p>See attached</p>",
		Attachments: []mail.Attachment{
			{Filename: "data.txt", ContentType: "text/plain", Data: []byte("hello")},
		},
	}))
	for _, want := range []string{"multipart/mixed", "See attached", "<p>See attached</p>", `filename="data.txt"`, "aGVsbG8="} {
		if !strings.Contains(rawMIME, want) {
			t.Fatalf("MIME missing %q:\n%s", want, rawMIME)
		}
	}

	// 3. Async SendQueued + QueueHandler
	fake.Reset()
	q := queue.NewMemoryQueue(queue.DefaultConfig())
	if err := m.SendQueued(ctx, q, mail.Message{To: []string{"queued@forest.dev"}, Subject: "Async", Text: "hi"}); err != nil {
		t.Fatalf("SendQueued: %v", err)
	}
	job, err := q.Dequeue(ctx, time.Second)
	if err != nil || job == nil || job.Type != mail.QueueJobType {
		t.Fatalf("Dequeue: job=%+v err=%v", job, err)
	}
	if err := m.QueueHandler()(ctx, job); err != nil {
		t.Fatalf("QueueHandler: %v", err)
	}
	if !fake.HasSentTo("queued@forest.dev", "Async") {
		t.Fatalf("queued mail was not delivered")
	}

	// 4. ResendDriver against mock HTTP API
	var received map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer re_test_key" {
			http.Error(w, "bad key", 401)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&received)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"em_123"}`))
	}))
	defer srv.Close()

	rm := mail.New(mail.NewResendDriver("re_test_key", srv.URL), "hi@forest.dev")
	if err := rm.Send(ctx, mail.Message{To: []string{"to@forest.dev"}, Subject: "Hello Resend", Text: "body"}); err != nil {
		t.Fatalf("ResendDriver Send: %v", err)
	}
	if received["subject"] != "Hello Resend" {
		t.Fatalf("unexpected Resend payload: %+v", received)
	}
}
