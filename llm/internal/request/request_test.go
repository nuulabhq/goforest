package request

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/core"
)

func TestDoRetriesTransientWithBodyRewind(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if string(body) != `{"ping":true}` {
			t.Errorf("attempt %d got body %q", attempts.Load(), string(body))
		}
		if attempts.Add(1) < 3 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("slow down"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, bytes.NewReader([]byte(`{"ping":true}`)))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := Do(srv.Client(), req, func(r *http.Response) error {
		b, _ := io.ReadAll(r.Body)
		return errors.New(string(b))
	})
	if err != nil {
		t.Fatalf("Do failed: %v", err)
	}
	defer resp.Body.Close()
	if attempts.Load() != 3 {
		t.Fatalf("expected 3 attempts, got %d", attempts.Load())
	}
}

func TestDoDoesNotRetryClientError(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("bad key"))
	}))
	defer srv.Close()

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, bytes.NewReader([]byte(`{}`)))
	_, err := Do(srv.Client(), req, func(r *http.Response) error {
		b, _ := io.ReadAll(r.Body)
		return errors.New(string(b))
	})
	if err == nil {
		t.Fatal("expected error")
	}
	var pe *core.ProviderError
	if !errors.As(err, &pe) || pe.Status != http.StatusUnauthorized || pe.Temporary() {
		t.Fatalf("unexpected error: %v", err)
	}
	if attempts.Load() != 1 {
		t.Fatalf("expected 1 attempt on 401, got %d", attempts.Load())
	}
}

func TestDoHonorsRetryAfterCapAndContextCancel(t *testing.T) {
	// Retry-After > 30s should not wait or retry.
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL, bytes.NewReader([]byte(`{}`)))
	_, err := Do(srv.Client(), req, func(r *http.Response) error { return errors.New("busy") })
	if err == nil || attempts.Load() != 1 {
		t.Fatalf("expected immediate failure on Retry-After=60s: err=%v attempts=%d", err, attempts.Load())
	}

	// Context cancelled during retry backoff should return context error.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer slow.Close()

	req2, _ := http.NewRequestWithContext(ctx, http.MethodPost, slow.URL, bytes.NewReader([]byte(`{}`)))
	_, err = Do(slow.Client(), req2, func(r *http.Response) error { return errors.New("429") })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}
}

func TestRetryAfterParsing(t *testing.T) {
	r := &http.Response{Header: http.Header{"Retry-After": []string{"7"}}}
	if got := retryAfter(r); got != 7*time.Second {
		t.Fatalf("seconds Retry-After = %v", got)
	}
	future := time.Now().Add(5 * time.Second).UTC().Format(http.TimeFormat)
	r2 := &http.Response{Header: http.Header{"Retry-After": []string{future}}}
	if got := retryAfter(r2); got <= 0 || got > 6*time.Second {
		t.Fatalf("date Retry-After = %v", got)
	}
	r3 := &http.Response{Header: http.Header{"Retry-After": []string{"not-a-date"}}}
	if got := retryAfter(r3); got != 0 {
		t.Fatalf("invalid Retry-After = %v", got)
	}
}
