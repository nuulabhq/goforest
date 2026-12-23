package resilience_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/resilience"
)

func TestRetryTimeoutAndFallback(t *testing.T) {
	ctx := context.Background()

	// 1. Retry recovers on attempt 3
	var attempts atomic.Int32
	p := resilience.NewPolicy(resilience.PolicyConfig{
		Retry: &resilience.RetryConfig{
			MaxAttempts: 3,
			BaseDelay:   2 * time.Millisecond,
			Jitter:      true,
		},
	})
	val, err := resilience.Execute(ctx, p, func(context.Context) (string, error) {
		if attempts.Add(1) < 3 {
			return "", errors.New("flaky network")
		}
		return "ok", nil
	})
	if err != nil || val != "ok" || attempts.Load() != 3 {
		t.Fatalf("retry failed: val=%q err=%v attempts=%d", val, err, attempts.Load())
	}

	// 2. Timeout fails fast with ErrTimeout
	tp := resilience.NewPolicy(resilience.PolicyConfig{Timeout: 20 * time.Millisecond})
	_, err = resilience.Execute(ctx, tp, func(c context.Context) (string, error) {
		select {
		case <-time.After(200 * time.Millisecond):
			return "too-late", nil
		case <-c.Done():
			return "", c.Err()
		}
	})
	if !errors.Is(err, resilience.ErrTimeout) {
		t.Fatalf("expected ErrTimeout, got %v", err)
	}

	// 3. Fallback returns degraded output
	fbVal, err := resilience.ExecuteWithFallback(ctx, tp,
		func(c context.Context) (string, error) {
			<-c.Done()
			return "", c.Err()
		},
		func(_ context.Context, _ error) (string, error) {
			return "flat-rate-fallback", nil
		},
	)
	if err != nil || fbVal != "flat-rate-fallback" {
		t.Fatalf("fallback failed: val=%q err=%v", fbVal, err)
	}
}

func TestCircuitBreakerTransitionsAndBulkheadAndHedge(t *testing.T) {
	ctx := context.Background()

	var transitions []string
	var mu sync.Mutex
	p := resilience.NewPolicy(resilience.PolicyConfig{
		Name: "carrier",
		CircuitBreaker: &resilience.CircuitBreakerConfig{
			FailureThreshold:    2,
			ResetTimeout:        30 * time.Millisecond,
			HalfOpenMaxRequests: 1,
			OnStateChange: func(_ string, from, to resilience.CircuitState) {
				mu.Lock()
				transitions = append(transitions, string(from)+"->"+string(to))
				mu.Unlock()
			},
		},
	})

	// 2 failures trip the circuit open
	for i := 0; i < 2; i++ {
		_, _ = resilience.Execute(ctx, p, func(context.Context) (int, error) {
			return 0, errors.New("upstream 500")
		})
	}
	if p.CircuitBreaker.State() != resilience.StateOpen {
		t.Fatalf("expected StateOpen, got %s", p.CircuitBreaker.State())
	}

	// While open -> ErrCircuitOpen immediately
	_, err := resilience.Execute(ctx, p, func(context.Context) (int, error) { return 1, nil })
	if !errors.Is(err, resilience.ErrCircuitOpen) {
		t.Fatalf("expected ErrCircuitOpen, got %v", err)
	}

	// After ResetTimeout -> HalfOpen probe succeeds -> Closed
	time.Sleep(40 * time.Millisecond)
	res, err := resilience.Execute(ctx, p, func(context.Context) (int, error) { return 42, nil })
	if err != nil || res != 42 || p.CircuitBreaker.State() != resilience.StateClosed {
		t.Fatalf("expected circuit recovery to Closed, res=%d err=%v state=%s", res, err, p.CircuitBreaker.State())
	}

	// Bulkhead rejects excess concurrency immediately when MaxQueue == 0
	bh := resilience.NewPolicy(resilience.PolicyConfig{
		Bulkhead: &resilience.BulkheadConfig{MaxConcurrent: 1, MaxQueue: 0},
	})
	started := make(chan struct{})
	release := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = resilience.Execute(ctx, bh, func(context.Context) (int, error) {
			close(started)
			<-release
			return 1, nil
		})
	}()
	<-started
	_, err = resilience.Execute(ctx, bh, func(context.Context) (int, error) { return 2, nil })
	close(release)
	wg.Wait()
	if !errors.Is(err, resilience.ErrBulkheadFull) {
		t.Fatalf("expected ErrBulkheadFull, got %v", err)
	}

	// Hedging picks faster speculative attempt
	var hedgeCall atomic.Int32
	hp := resilience.NewPolicy(resilience.PolicyConfig{
		Hedge: &resilience.HedgeConfig{MaxHedges: 1, Delay: 15 * time.Millisecond},
	})
	got, err := resilience.Execute(ctx, hp, func(c context.Context) (string, error) {
		n := hedgeCall.Add(1)
		if n == 1 {
			select {
			case <-time.After(200 * time.Millisecond):
				return "slow", nil
			case <-c.Done():
				return "", c.Err()
			}
		}
		return "fast-hedge", nil
	})
	if err != nil || got != "fast-hedge" {
		t.Fatalf("hedge failed: got=%q err=%v", got, err)
	}
}

func TestResilienceHTTPInterceptorAndModulePresets(t *testing.T) {
	app := forest.New([]*forest.Module{
		resilience.Module(resilience.Config{
			Presets: map[string]resilience.PolicyConfig{
				"fast-timeout": {Timeout: 15 * time.Millisecond},
				"fragile": {
					CircuitBreaker: &resilience.CircuitBreakerConfig{
						FailureThreshold: 1,
						ResetTimeout:     2 * time.Second,
					},
				},
			},
		}),
		forest.NewModule("shipping").Controllers(forest.ControllerFunc(func(r *forest.Router) {
			r.GET("/slow", func(c *forest.Ctx) error {
				time.Sleep(80 * time.Millisecond)
				return c.OK("done")
			}).Interceptors(resilience.PresetInterceptor("fast-timeout"))

			r.GET("/flaky", func(c *forest.Ctx) error {
				return errors.New("carrier down")
			}).Interceptors(resilience.PresetInterceptor("fragile"))

			r.GET("/fallback", func(c *forest.Ctx) error {
				time.Sleep(80 * time.Millisecond)
				return c.OK("done")
			}).Interceptors(resilience.PresetInterceptor("fast-timeout", func(c *forest.Ctx, _ error) error {
				return c.OK(map[string]any{"price": 5.0, "fallback": true})
			}))
		})),
	})
	if err := app.Init(context.Background()); err != nil {
		t.Fatalf("app.Init: %v", err)
	}

	// 1. Timeout -> 504 Gateway Timeout
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/slow", nil))
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("expected 504 Gateway Timeout, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. First failure trips circuit; second request gets 503 + Retry-After header
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/flaky", nil))
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/flaky", nil))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 503 with Retry-After, got %d hdr=%q", rec.Code, rec.Header().Get("Retry-After"))
	}

	// 3. Fallback handler answers 200 degraded payload
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/fallback", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"fallback":true`) {
		t.Fatalf("expected fallback 200 payload, got %d: %s", rec.Code, rec.Body.String())
	}
}
