package idempotency_test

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
	"github.com/nuulabhq/goforest/idempotency"
)

func TestIdempotencyHTTPReplayMismatchInFlightAndEncryption(t *testing.T) {
	store := idempotency.NewMemoryStore()
	encKey := []byte("0123456789abcdef0123456789abcdef") // 32-byte AES-256-GCM key
	var charges atomic.Int32
	gate := make(chan struct{})
	entered := make(chan struct{})
	useGate := atomic.Bool{}

	app := forest.New([]*forest.Module{
		idempotency.Module(idempotency.Config{
			Store:         store,
			RequireKey:    true,
			EncryptionKey: encKey,
		}),
		forest.NewModule("payments").Controllers(forest.ControllerFunc(func(r *forest.Router) {
			r.POST("/charge", func(c *forest.Ctx) error {
				if useGate.Load() {
					close(entered)
					<-gate
				}
				n := charges.Add(1)
				return c.Created(map[string]any{"charge_num": n, "status": "paid"})
			}).Interceptors(idempotency.Interceptor(idempotency.Config{
				Store:         store,
				RequireKey:    true,
				EncryptionKey: encKey,
			}))
		})),
	})
	if err := app.Init(context.Background()); err != nil {
		t.Fatalf("app.Init: %v", err)
	}

	// 1. Missing Idempotency-Key -> 400 Bad Request
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/charge", strings.NewReader(`{"amount":100}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without key, got %d", rec.Code)
	}

	// 2. First request executes once (201 Created)
	req1 := httptest.NewRequest(http.MethodPost, "/charge", strings.NewReader(`{"amount":100}`))
	req1.Header.Set("Idempotency-Key", "pay-001")
	rec1 := httptest.NewRecorder()
	app.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusCreated || charges.Load() != 1 {
		t.Fatalf("expected 201 and 1 charge, got code=%d charges=%d", rec1.Code, charges.Load())
	}

	// 3. Exact retry replays cached encrypted receipt with Idempotent-Replayed: true (charges stays 1!)
	req2 := httptest.NewRequest(http.MethodPost, "/charge", strings.NewReader(`{"amount":100}`))
	req2.Header.Set("Idempotency-Key", "pay-001")
	rec2 := httptest.NewRecorder()
	app.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusCreated || rec2.Header().Get("Idempotent-Replayed") != "true" || charges.Load() != 1 {
		t.Fatalf("expected replayed 201, got code=%d hdr=%q charges=%d body=%s",
			rec2.Code, rec2.Header().Get("Idempotent-Replayed"), charges.Load(), rec2.Body.String())
	}
	if rec1.Body.String() != rec2.Body.String() {
		t.Fatalf("replayed body mismatch: %q vs %q", rec1.Body.String(), rec2.Body.String())
	}

	// 4. Same key with DIFFERENT payload -> 422 Unprocessable Entity
	req3 := httptest.NewRequest(http.MethodPost, "/charge", strings.NewReader(`{"amount":999}`))
	req3.Header.Set("Idempotency-Key", "pay-001")
	rec3 := httptest.NewRecorder()
	app.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 on payload mismatch, got %d", rec3.Code)
	}

	// 5. Concurrent duplicate while in-flight -> 409 Conflict + Retry-After
	useGate.Store(true)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		r := httptest.NewRequest(http.MethodPost, "/charge", strings.NewReader(`{"amount":200}`))
		r.Header.Set("Idempotency-Key", "pay-002")
		app.ServeHTTP(httptest.NewRecorder(), r)
	}()
	<-entered
	rDup := httptest.NewRequest(http.MethodPost, "/charge", strings.NewReader(`{"amount":200}`))
	rDup.Header.Set("Idempotency-Key", "pay-002")
	recDup := httptest.NewRecorder()
	app.ServeHTTP(recDup, rDup)
	close(gate)
	wg.Wait()
	if recDup.Code != http.StatusConflict || recDup.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 409 Conflict for in-flight duplicate, got %d", recDup.Code)
	}
}

func TestIdempotencyOnceCrossTransport(t *testing.T) {
	ctx := context.Background()
	store := idempotency.NewMemoryStore()
	encKey := []byte("0123456789abcdef0123456789abcdef")
	runs := 0

	type orderReceipt struct {
		ID string `json:"id"`
	}

	r1, replayed1, err := idempotency.Once(ctx, store, "gql-order-7", map[string]int{"qty": 2}, time.Minute,
		func(context.Context) (orderReceipt, error) {
			runs++
			return orderReceipt{ID: "ord_7"}, nil
		}, encKey)
	if err != nil || replayed1 || r1.ID != "ord_7" || runs != 1 {
		t.Fatalf("first Once failed: res=%+v replayed=%v err=%v runs=%d", r1, replayed1, err, runs)
	}

	r2, replayed2, err := idempotency.Once(ctx, store, "gql-order-7", map[string]int{"qty": 2}, time.Minute,
		func(context.Context) (orderReceipt, error) {
			runs++
			return orderReceipt{ID: "ord_SHOULD_NOT_RUN"}, nil
		}, encKey)
	if err != nil || !replayed2 || r2.ID != "ord_7" || runs != 1 {
		t.Fatalf("second Once failed: res=%+v replayed=%v err=%v runs=%d", r2, replayed2, err, runs)
	}

	if _, _, err := idempotency.Once(ctx, store, "gql-order-7", map[string]int{"qty": 99}, time.Minute,
		func(context.Context) (orderReceipt, error) { return orderReceipt{}, nil }, encKey); !errors.Is(err, idempotency.ErrFingerprintMismatch) {
		t.Fatalf("expected ErrFingerprintMismatch, got %v", err)
	}
}
