package mail

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (fn transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func example() Message {
	return Message{
		From: "Forest Team <sender@example.test>", To: []string{"Visitor <user@example.test>", "second@example.test"},
		CC: []string{"clerk@example.test"}, BCC: []string{"private@example.test"}, ReplyTo: "support@example.test",
		Subject: "Code", Text: "Body", HTML: "<p>Body</p>", Headers: map[string]string{"X-Forest": "fixture"},
		Attachments: []Attachment{{Filename: "report.txt", ContentType: "text/plain", Data: []byte("test file")}},
	}
}

func TestHTTPProviderContracts(t *testing.T) {
	cases := []struct{ provider, key, endpoint, header, auth, accepted, attachment string }{
		{"resend", "RESEND_API_KEY", "api.resend.com/emails", "Authorization", "Bearer secret", `{"id":"id"}`, "attachments.0.content"},
		{"mailgun", "MAILGUN_API_KEY", "api.eu.mailgun.net/v3/mg.example.test/messages", "Authorization", "Basic YXBpOnNlY3JldA==", `{"id":"id"}`, ""},
		{"postmark", "POSTMARK_SERVER_TOKEN", "api.postmarkapp.com/email", "X-Postmark-Server-Token", "secret", `{"ErrorCode":0}`, "Attachments.0.Content"},
		{"sendgrid", "SENDGRID_API_KEY", "api.eu.sendgrid.com/v3/mail/send", "Authorization", "Bearer secret", "", "attachments.0.content"},
		{"brevo", "BREVO_API_KEY", "api.brevo.com/v3/smtp/email", "api-key", "secret", `{"messageId":"id"}`, "attachment.0.content"},
		{"mailjet", "MAILJET_API_KEY", "api.us.mailjet.com/v3.1/send", "Authorization", "Basic c2VjcmV0OnBhc3M=", `{"Messages":[{"Status":"success"}]}`, "Messages.0.Attachments.0.Base64Content"},
		{"ses", "AWS_ACCESS_KEY_ID", "email.us-east-1.amazonaws.com/v2/email/outbound-emails", "Authorization", "AWS4-HMAC-SHA256 Credential=secret/", `{"MessageId":"id"}`, "Content.Simple.Attachments.0.RawContent"},
		{"mailersend", "MAILERSEND_API_KEY", "api.mailersend.com/v1/email", "Authorization", "Bearer secret", "", "attachments.0.content"},
		{"sparkpost", "SPARKPOST_API_KEY", "api.eu.sparkpost.com/api/v1/transmissions", "Authorization", "secret", `{"results":{"total_accepted_recipients":4,"total_rejected_recipients":0}}`, "content.attachments.0.data"},
		{"smtp2go", "SMTP2GO_API_KEY", "api.smtp2go.com/v3/email/send", "X-Smtp2go-Api-Key", "secret", `{"data":{"succeeded":4,"failed":0,"failures":[]}}`, "attachments.0.fileblob"},
		{"zeptomail", "ZEPTOMAIL_SEND_TOKEN", "api.zeptomail.eu/v1.1/email", "Authorization", "Zoho-enczapikey secret", `{"data":[{"code":"EM_104"}]}`, "attachments.0.content"},
		{"mandrill", "MANDRILL_API_KEY", "mandrillapp.com/api/1.4/messages/send.json", "Authorization", "", `[{"status":"sent"},{"status":"queued"},{"status":"sent"},{"status":"sent"}]`, "message.attachments.0.content"},
		{"loops", "LOOPS_API_KEY", "app.loops.so/api/v1/transactional", "Authorization", "Bearer secret", `{"success":true}`, ""},
		{"gmail-api", "GMAIL_ACCESS_TOKEN", "gmail.googleapis.com/gmail/v1/users/me/messages/send", "Authorization", "Bearer secret", `{"id":"id"}`, ""},
		{"microsoft-graph", "MICROSOFT_GRAPH_ACCESS_TOKEN", "graph.microsoft.com/v1.0/users/sender@example.test/sendMail", "Authorization", "Bearer secret", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.provider, func(t *testing.T) {
			msg := example()
			env := map[string]string{
				"FOREST_MAIL_PROVIDER": tc.provider, "FOREST_MAIL_FROM": msg.From, "FOREST_MAIL_TIMEOUT": "2s", tc.key: "secret",
				"MAILGUN_DOMAIN": "mg.example.test", "MAILGUN_REGION": "eu", "SENDGRID_REGION": "eu", "SPARKPOST_REGION": "eu", "MAILJET_REGION": "us", "MAILJET_SECRET_KEY": "pass", "ZEPTOMAIL_REGION": "eu", "LOOPS_TRANSACTIONAL_ID": "template",
				"AWS_REGION": "us-east-1", "AWS_SECRET_ACCESS_KEY": "pass", "AWS_SESSION_TOKEN": "temporary", "MICROSOFT_GRAPH_MAILBOX": "sender@example.test",
			}
			m, err := fromEnv(func(k string) string { return env[k] })
			if err != nil {
				t.Fatal(err)
			}
			if tc.provider == "loops" {
				msg = Message{To: msg.To[:1], Subject: msg.Subject, Text: msg.Text, HTML: msg.HTML}
			}
			msg.From = ""
			called := 0
			m.driver.(*HTTPDriver).client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
				called++
				if r.Method != "POST" || r.URL.String() != "https://"+tc.endpoint {
					t.Fatalf("unexpected endpoint %s", r.URL)
				}
				if until, ok := r.Context().Deadline(); !ok || time.Until(until) > 2*time.Second {
					t.Fatal("timeout not applied")
				}
				auth := r.Header.Get(tc.header)
				if tc.provider == "ses" {
					if !strings.HasPrefix(auth, tc.auth) || !strings.Contains(auth, "/us-east-1/ses/aws4_request") || r.Header.Get("X-Amz-Security-Token") != "temporary" {
						t.Fatal("SES credentials were not signed")
					}
				} else if auth != tc.auth {
					t.Fatal("unexpected provider authentication")
				}
				data, err := io.ReadAll(r.Body)
				if err != nil {
					t.Fatal(err)
				}
				if tc.provider != "mandrill" && bytes.Contains(data, []byte("secret")) {
					t.Fatal("credential in body")
				}
				switch tc.provider {
				case "mailgun":
					checkMailgun(t, r.Header.Get("Content-Type"), data)
				case "gmail-api", "microsoft-graph":
					var raw []byte
					if tc.provider == "gmail-api" {
						var m struct{ Raw string }
						if err = json.Unmarshal(data, &m); err != nil {
							t.Fatal(err)
						}
						raw, err = base64.URLEncoding.DecodeString(m.Raw)
					} else {
						if r.Header.Get("Content-Type") != "text/plain" {
							t.Fatal("wrong Graph content type")
						}
						raw, err = base64.StdEncoding.DecodeString(string(data))
					}
					if err != nil {
						t.Fatal(err)
					}
					message, err := mail.ReadMessage(bytes.NewReader(raw))
					if err != nil {
						t.Fatal(err)
					}
					if !strings.Contains(message.Header.Get("Bcc"), "private@example.test") || message.Header.Get("X-Forest") != "fixture" {
						t.Fatalf("missing routing or custom header")
					}
				default:
					if r.Header.Get("Content-Type") != "application/json" {
						t.Fatal("wrong content type")
					}
					var o map[string]any
					if err := json.Unmarshal(data, &o); err != nil {
						t.Fatal(err)
					}
					for _, want := range []string{"Body", "Code", "user@example.test"} {
						if !strings.Contains(string(data), want) {
							t.Fatal("missing", want)
						}
					}
					if tc.provider == "loops" {
						if o["transactionalId"] != "template" || o["addToAudience"] != false || o["email"] != "user@example.test" {
							t.Fatal("wrong Loops template")
						}
						break
					}
					for _, want := range []string{"sender@example.test", "second@example.test", "clerk@example.test", "private@example.test", "support@example.test", "X-Forest", "report.txt"} {
						if !strings.Contains(string(data), want) {
							t.Fatal("missing", want)
						}
					}
					var part any = o
					for _, key := range strings.Split(tc.attachment, ".") {
						if key == "0" {
							part = part.([]any)[0]
						} else {
							part = part.(map[string]any)[key]
						}
					}
					if part != "dGVzdCBmaWxl" {
						t.Fatal("incorrect attachment encoding")
					}
					if tc.provider == "mandrill" && o["key"] != "secret" {
						t.Fatal("missing Mandrill key")
					}
					if tc.provider == "sparkpost" {
						for _, entry := range o["recipients"].([]any) {
							row := entry.(map[string]any)["address"].(map[string]any)
							if row["header_to"] != strings.Join(msg.To, ", ") {
								t.Fatal("blind recipient visible")
							}
						}
					}
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.accepted))}, nil
			})
			if err := m.Send(t.Context(), msg); err != nil {
				t.Fatal(err)
			}
			if called != 1 {
				t.Fatal("wrong number of attempts")
			}
			if tc.provider == "loops" && m.Send(t.Context(), example()) == nil {
				t.Fatal("silently dropped unsendable options")
			}
		})
	}
}

func checkMailgun(t *testing.T, contentType string, data []byte) {
	t.Helper()
	typ, params, err := mime.ParseMediaType(contentType)
	if err != nil || typ != "multipart/form-data" {
		t.Fatal("expected multipart")
	}
	form, err := multipart.NewReader(bytes.NewReader(data), params["boundary"]).ReadForm(1 << 16)
	if err != nil {
		t.Fatal(err)
	}
	defer form.RemoveAll()
	msg := example()
	expected := map[string][]string{"from": {msg.From}, "to": msg.To, "cc": msg.CC, "bcc": msg.BCC, "h:Reply-To": {msg.ReplyTo}, "h:X-Forest": {"fixture"}, "subject": {msg.Subject}, "text": {msg.Text}, "html": {msg.HTML}}
	if !reflect.DeepEqual(form.Value, expected) {
		t.Fatal("invalid Mailgun multipart fields", form.Value)
	}
	attachment := form.File["attachment"][0]
	if attachment.Filename != "report.txt" || attachment.Header.Get("Content-Type") != "text/plain" {
		t.Fatal("file metadata")
	}
	file, err := attachment.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	blob, err := io.ReadAll(file)
	if err != nil || string(blob) != "test file" {
		t.Fatal("file contents")
	}
}

func TestMailAPIAcceptance(t *testing.T) {
	for provider, body := range map[string]string{
		"mailjet": `{"Messages":[{"Status":"error"}]}`, "mailersend": `{"warnings":[{"type":"ALL_SUPPRESSED"}]}`,
		"postmark": `{"ErrorCode":300}`, "mandrill": `[{"status":"queued"},{"status":"rejected"}]`,
		"sparkpost": `{"results":{"total_accepted_recipients":1,"total_rejected_recipients":1}}`,
		"smtp2go":   `{"data":{"succeeded":1,"failed":1}}`, "loops": `{"success":false}`,
	} {
		if accepted(provider, []byte(body)) {
			t.Errorf("%s accepted partial delivery", provider)
		}
	}
}

func TestTransportIsolation(t *testing.T) {
	var attempts atomic.Int32
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { attempts.Add(100) }))
	defer next.Close()
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, next.URL, http.StatusTemporaryRedirect)
			return
		}
		http.Error(w, "private identity and secret", 429)
	}))
	defer src.Close()
	for _, path := range []string{"/redirect", "/fail"} {
		d, err := NewHTTPDriver(HTTPConfig{Provider: "postmark", APIKey: "secret", Endpoint: src.URL + path})
		if err != nil {
			t.Fatal(err)
		}
		err = d.Send(t.Context(), example())
		delivery, ok := errors.AsType[*DeliveryError](err)
		if !ok || strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "secret") {
			t.Fatal("unsafe delivery error")
		}
		if path == "/fail" && delivery.StatusCode != 429 {
			t.Fatal("missing failure status")
		}
	}
	if attempts.Load() != 2 {
		t.Fatal("followed redirect or retried")
	}
	d, err := NewHTTPDriver(HTTPConfig{Provider: "resend", APIKey: "secret", Client: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) { return nil, errors.New("private info") })}})
	if err != nil {
		t.Fatal(err)
	}
	if err = d.Send(t.Context(), example()); err == nil || strings.Contains(err.Error(), "private") {
		t.Fatal("unredacted transport error")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(d.Send(ctx, example()), context.Canceled) {
		t.Fatal("cancelled request continued")
	}
}

func TestProviderSettings(t *testing.T) {
	t.Setenv("FOREST_MAIL_PROVIDER", "resend")
	t.Setenv("FOREST_MAIL_FROM", "sender@example.test")
	t.Setenv("RESEND_API_KEY", "test")
	if _, err := FromEnv(); err != nil {
		t.Fatal(err)
	}
	for _, inputs := range []map[string]string{
		{"FOREST_MAIL_PROVIDER": "unknown"},
		{"FOREST_MAIL_PROVIDER": "resend", "RESEND_API_KEY": "key\r\nInjected: yes"},
		{"FOREST_MAIL_PROVIDER": "mailgun", "MAILGUN_API_KEY": "key"},
		{"FOREST_MAIL_PROVIDER": "mailgun", "MAILGUN_API_KEY": "key", "MAILGUN_DOMAIN": "bad/path"},
		{"FOREST_MAIL_PROVIDER": "mailjet", "MAILJET_API_KEY": "key"},
		{"FOREST_MAIL_PROVIDER": "ses", "AWS_ACCESS_KEY_ID": "id", "AWS_SECRET_ACCESS_KEY": "s", "AWS_REGION": "malformed"},
		{"FOREST_MAIL_PROVIDER": "sendgrid", "SENDGRID_API_KEY": "key", "SENDGRID_REGION": "x"},
		{"FOREST_MAIL_PROVIDER": "smtp", "SMTP_HOST": "relay.test", "SMTP_SECURITY": "plain"},
		{"FOREST_MAIL_PROVIDER": "microsoft365", "SMTP_USERNAME": "example", "SMTP_PASSWORD": "pw"},
		{"FOREST_MAIL_PROVIDER": "resend", "RESEND_API_KEY": "key", "FOREST_MAIL_TIMEOUT": "0s"},
	} {
		inputs["FOREST_MAIL_FROM"] = "sender@example.test"
		if _, err := fromEnv(func(k string) string { return inputs[k] }); err == nil {
			t.Errorf("invalid %s settings", inputs["FOREST_MAIL_PROVIDER"])
		}
	}
	for _, ep := range []string{"http://example.com", "https://u:p@example.com/", "https://host.example/path?q=s", "https://host.example/path#fragment"} {
		if _, err := NewHTTPDriver(HTTPConfig{Provider: "resend", APIKey: "test", Endpoint: ep}); err == nil {
			t.Error("accepted unsafe endpoint")
		}
	}
}

func TestMailLogsHideCredentials(t *testing.T) {
	const secret = "secret-should-stay-private"
	h := HTTPConfig{Provider: "mailjet", APIKey: secret, Secret: secret}
	d, err := NewHTTPDriver(h)
	if err != nil {
		t.Fatal(err)
	}
	s := SMTPConfig{Host: "relay.test", Username: "account", Password: secret}
	for _, value := range []any{h, d, s, NewSMTPDriver(s)} {
		var b bytes.Buffer
		fmt.Fprintf(&b, "%+v %#v", value, value)
		slog.New(slog.NewJSONHandler(&b, nil)).Info("mail configuration", "value", value)
		if strings.Contains(b.String(), secret) {
			t.Fatalf("leaked credentials from %T", value)
		}
	}
}

func TestAPIOAuthSource(t *testing.T) {
	calls := 0
	d, err := NewHTTPDriver(HTTPConfig{Provider: "gmail-api",
		AccessToken: func(context.Context) (string, error) { calls++; return fmt.Sprint(calls), nil },
		Client: &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
			if r.Header.Get("Authorization") != fmt.Sprint("Bearer ", calls) {
				t.Fatal("old token")
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = d.Send(t.Context(), example()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 2 {
		t.Fatal("token was not renewed")
	}
}
