package mail

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http/httptest"
	"net/mail"
	"net/textproto"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSMTPAndOAuth(t *testing.T) {
	// The only SMTP peer is a disposable loopback socket. Use a trusted test
	// certificate to exercise both TLS handshakes with verification enabled.
	cert := httptest.NewTLSServer(nil)
	cert.Close()
	roots := x509.NewCertPool()
	roots.AddCert(cert.Certificate())
	for _, implicit := range []bool{true, false} {
		t.Run(fmt.Sprintf("implicit=%v", implicit), func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			done := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					done <- err
					return
				}
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(4 * time.Second))
				done <- serveSMTP(conn, cert.TLS, implicit)
			}()
			cfg := SMTPConfig{Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port, Username: "sender@example.test", UseTLS: implicit, UseStartTLS: !implicit, Timeout: 3 * time.Second}
			var d *SMTPDriver
			if implicit {
				cfg.Password = "password"
				d = NewSMTPDriver(cfg)
			} else {
				d, err = NewOAuthSMTPDriver(cfg, func(context.Context) (string, error) { return "token", nil })
				if err != nil {
					t.Fatal(err)
				}
			}
			d.tls.RootCAs = roots
			err = d.Send(t.Context(), example())
			if err != nil {
				t.Error(err)
			}
			if err = <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func serveSMTP(conn net.Conn, cfg *tls.Config, implicit bool) error {
	if implicit {
		conn = tls.Server(conn, cfg)
	}
	c := textproto.NewConn(conn)
	if err := c.PrintfLine("220 test SMTP"); err != nil {
		return err
	}
	command := func(prefix, reply string) error {
		actual, err := c.ReadLine()
		if err != nil {
			return err
		}
		if !strings.HasPrefix(actual, prefix) {
			return fmt.Errorf("expected %q got %q", prefix, actual)
		}
		return c.PrintfLine("%s", reply)
	}
	if !implicit {
		if err := command("EHLO ", "250-test\r\n250 STARTTLS"); err != nil {
			return err
		}
		if err := command("STARTTLS", "220 begin"); err != nil {
			return err
		}
		conn = tls.Server(conn, cfg)
		c = textproto.NewConn(conn)
	}
	if err := command("EHLO ", "250-test\r\n250 AUTH PLAIN XOAUTH2"); err != nil {
		return err
	}
	auth := "XOAUTH2 " + base64.StdEncoding.EncodeToString([]byte("user=sender@example.test\x01auth=Bearer token\x01\x01"))
	if implicit {
		auth = "PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00sender@example.test\x00password"))
	}
	if err := command("AUTH "+auth, "235 authenticated"); err != nil {
		return err
	}
	if err := command("MAIL FROM:<sender@example.test>", "250 ok"); err != nil {
		return err
	}
	for _, addr := range []string{"user", "second", "clerk", "private"} {
		if err := command("RCPT TO:<"+addr+"@example.test>", "250 ok"); err != nil {
			return err
		}
	}
	if err := command("DATA", "354 continue"); err != nil {
		return err
	}
	data, err := c.ReadDotBytes()
	if err != nil {
		return err
	}
	if bytes.Contains(data, []byte("private@example.test")) {
		return errors.New("blind recipient exposed in DATA")
	}
	if !bytes.Contains(data, []byte("X-Forest: fixture")) {
		return errors.New("custom header missing")
	}
	if err = c.PrintfLine("250 queued"); err != nil {
		return err
	}
	return command("QUIT", "221 done")
}

func TestSMTPRefusesDowngradeAndHonorsCancellation(t *testing.T) {
	for _, stall := range []bool{false, true} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan string, 1)
		go func() {
			c, err := ln.Accept()
			if err != nil {
				done <- err.Error()
				return
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(3 * time.Second))
			r := bufio.NewReader(c)
			if stall {
				cancel()
			} else {
				fmt.Fprint(c, "220 ready\r\n")
				r.ReadString('\n')
				fmt.Fprint(c, "250 SMTP\r\n")
			}
			line, _ := r.ReadString('\n')
			done <- line
		}()
		d := NewSMTPDriver(SMTPConfig{Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, UseStartTLS: true, Timeout: time.Second})
		err = d.Send(ctx, example())
		cancel()
		if err == nil || stall && !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected result %v", err)
		}
		if sent := <-done; sent != "" {
			t.Fatalf("continued after missing STARTTLS or cancellation: %q", sent)
		}
	}
}

func TestSMTPEnv(t *testing.T) {
	for _, tc := range []struct {
		provider string
		port     int
		host     string
		oauth    bool
	}{
		{"gmail", 465, "smtp.gmail.com", false},
		{"microsoft365", 587, "smtp.office365.com", true},
		{"smtp", 2525, "relay.example.test", false},
	} {
		env := map[string]string{"FOREST_MAIL_FROM": "sender@example.test", "FOREST_MAIL_PROVIDER": tc.provider, "SMTP_USERNAME": "sender@example.test", "SMTP_PORT": strconv.Itoa(tc.port), "SMTP_HOST": "relay.example.test"}
		if tc.oauth {
			env["SMTP_ACCESS_TOKEN"] = "token"
		} else {
			env["SMTP_PASSWORD"] = "pw"
		}
		mailer, err := fromEnv(func(k string) string { return env[k] })
		if err != nil {
			t.Fatal(err)
		}
		d := mailer.driver.(*SMTPDriver)
		if d.cfg.Host != tc.host || d.cfg.Port != tc.port || d.cfg.UseTLS != (tc.port == 465) || d.cfg.UseStartTLS != (tc.port != 465) || (d.accessToken != nil) != tc.oauth {
			t.Fatal("wrong SMTP preset")
		}
	}
}

func TestMIMEAlternativesAndHeaders(t *testing.T) {
	m := example()
	m.Subject = "A receipt for Zoë"
	m.Attachments[0].Data = bytes.Repeat([]byte("a"), 2000)
	m.Attachments[0].Filename = "Fôrest.pdf"
	msg, err := mail.ReadMessage(bytes.NewReader(BuildMIME(m)))
	if err != nil {
		t.Fatal(err)
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if err != nil || subject != m.Subject {
		t.Fatal("UTF-8 subject lost")
	}
	_, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	mixed := multipart.NewReader(msg.Body, params["boundary"])
	alternative, err := mixed.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	mediaType, p, _ := mime.ParseMediaType(alternative.Header.Get("Content-Type"))
	if mediaType != "multipart/alternative" {
		t.Fatalf("unexpected body: %s", mediaType)
	}
	bodies := multipart.NewReader(alternative, p["boundary"])
	for _, want := range []string{m.Text, m.HTML} {
		part, err := bodies.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(part)
		if err != nil || string(data) != want {
			t.Fatalf("body %s err %v", data, err)
		}
	}
	attachment, err := mixed.NextPart()
	if err != nil || attachment.FileName() != m.Attachments[0].Filename {
		t.Fatalf("missing file: %v", err)
	}
	data, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, attachment))
	if err != nil || !bytes.Equal(data, m.Attachments[0].Data) {
		t.Fatal("invalid base64 file contents")
	}
	for _, invalid := range []func(*Message){
		func(m *Message) { m.Subject = "x\r\nInjected: true" },
		func(m *Message) { m.To[0] = "one@example.test, two@example.test" },
		func(m *Message) { m.Headers["Bcc"] = "visitor@example.test" },
		func(m *Message) { m.Headers["X-Forest"] = "x\r\nBcc: visitor@example.test" },
		func(m *Message) { m.Attachments[0].Filename = "a\nb" },
		func(m *Message) { m.Attachments[0].ContentType = "text/plain\r\nBcc: visitor@example.test" },
	} {
		message := example()
		invalid(&message)
		if BuildMIME(message) != nil {
			t.Fatal("accepted an invalid message")
		}
	}
}
