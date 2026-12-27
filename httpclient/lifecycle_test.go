package httpclient_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nuulabhq/goforest/httpclient"
)

type testTransport func(*http.Request) (*http.Response, error)

func (f testTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRawHeaderTimeoutAndBufferedOverride(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	c := httpclient.New(httpclient.Config{
		BaseURL: "http://forest.test", Timeout: 50 * time.Millisecond,
		Transport: testTransport(func(r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/headers" {
				<-r.Context().Done()
				return nil, context.Cause(r.Context())
			}
			d, ok := r.Context().Deadline()
			if !ok || time.Until(d) < 500*time.Millisecond {
				t.Errorf("per-call timeout did not override the client timeout: %v", d)
			}
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		}),
	})
	if _, err := c.DoRaw(ctx, "GET", "/headers", nil); !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatalf("raw header timeout = %v, parent context = %v", err, ctx.Err())
	}
	if _, err := httpclient.Get[any](ctx, c, "/override", httpclient.WithTimeout(time.Second)); err != nil {
		t.Fatal(err)
	}
}

type stalledPart struct {
	reading, unblock, finished chan struct{}
	once                       sync.Once
}

func (p *stalledPart) Read([]byte) (int, error) {
	close(p.reading)
	<-p.unblock
	close(p.finished)
	return 0, io.EOF
}
func (p *stalledPart) Close() error {
	p.once.Do(func() { close(p.unblock) })
	return nil
}

func TestMultipartBlockedRead(t *testing.T) {
	for _, tc := range []struct {
		name     string
		closable bool
		raw      bool
	}{
		{"typed-closable", true, false},
		{"raw-closable", true, true},
		{"plain-reader", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			part := &stalledPart{reading: make(chan struct{}), unblock: make(chan struct{}), finished: make(chan struct{})}
			defer part.Close()
			var reader io.Reader = part
			if !tc.closable {
				reader = struct{ io.Reader }{part}
			}
			form := httpclient.NewMultipartForm().AddFile("map", "map.bin", reader)
			c := httpclient.New(httpclient.Config{
				BaseURL: "http://forest.test", Timeout: 5 * time.Second,
				Transport: testTransport(func(r *http.Request) (*http.Response, error) {
					defer r.Body.Close()
					// The transport cannot complete until the pipe releases its reader.
					_, _ = io.Copy(io.Discard, r.Body)
					return nil, context.Cause(r.Context())
				}),
			})
			result := make(chan error, 1)
			go func() {
				if tc.raw {
					_, err := c.PostMultipartRaw(ctx, "/map", form)
					result <- err
					return
				}
				_, err := httpclient.PostMultipart[any](ctx, c, "/map", form)
				result <- err
			}()
			select {
			case <-part.reading:
			case <-time.After(2 * time.Second):
				t.Fatal("source did not start")
			}
			cancel()
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled upload returned %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("canceled upload blocked on input")
			}
			// The producer must no longer consult the original form.
			form.Files[0] = httpclient.MultipartFile{}
			if !tc.closable {
				_ = part.Close()
			}
			select {
			case <-part.finished:
			case <-time.After(2 * time.Second):
				t.Fatal("source was never released")
			}
		})
	}
}

func TestTypedMultipartResponseDeadline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	for _, tc := range []struct {
		timeout, override time.Duration
	}{
		{100 * time.Millisecond, 0},
		{5 * time.Second, 100 * time.Millisecond},
	} {
		c := httpclient.New(httpclient.Config{BaseURL: srv.URL, Timeout: tc.timeout})
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		form := httpclient.NewMultipartForm().AddFile("map", "map.svg", strings.NewReader("<svg/>"))
		_, err := httpclient.PostMultipart[any](ctx, c, "/map", form, httpclient.WithTimeout(tc.override))
		parentErr := ctx.Err()
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || parentErr != nil {
			t.Fatalf("typed multipart deadline returned %v, parent context %v", err, parentErr)
		}
	}
}

func TestWebSocketInterceptorURLAndHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("signature") != "added" || r.URL.Path != "/signed" || r.Host != "stream.example" {
			http.Error(w, "unexpected upgrade target", http.StatusBadRequest)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err == nil {
			_ = conn.CloseNow()
		}
	}))
	defer srv.Close()
	c := httpclient.New(httpclient.Config{BaseURL: srv.URL}).UseRequest(func(r *http.Request) error {
		r.URL.Path = "/signed"
		r.URL.RawQuery = "signature=added"
		r.Host = "stream.example"
		return nil
	})
	conn, _, err := c.DialWebSocket(t.Context(), "/ws", &httpclient.WebSocketOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.CloseNow()
}

// Exercise the standard transport while the request body is still being
// uploaded. An implementation waiting for the source to finish here would
// never observe the per-call deadline.
func TestMultipartDeadlineDuringRead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	defer srv.Close()
	part := &stalledPart{reading: make(chan struct{}), unblock: make(chan struct{}), finished: make(chan struct{})}
	defer part.Close()
	form := httpclient.NewMultipartForm().AddFile("map", "map.bin", part)
	result := make(chan error, 1)
	go func() {
		client := httpclient.New(httpclient.Config{BaseURL: srv.URL})
		_, err := httpclient.PostMultipart[any](t.Context(), client, "/map", form, httpclient.WithTimeout(200*time.Millisecond))
		result <- err
	}()
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected deadline, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stalled upload ignored deadline")
	}
	select {
	case <-part.finished:
	case <-time.After(2 * time.Second):
		t.Fatal("deadline failed to unblock source")
	}
}
