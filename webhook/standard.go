package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest"
)

/* ───────────────────────── Standard Webhooks Signing Helpers ───────────────────────── */

// SignStandard computes a Standard Webhooks v1 signature (`v1,<base64>`) over
// `<msgID>.<unixTimestamp>.<body>`. If secret has a "whsec_" prefix, the suffix is
// base64-decoded as the HMAC key; otherwise secret bytes are used directly.
func SignStandard(secret, msgID string, ts int64, body []byte) string {
	key := decodeWebhookSecret(secret)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(msgID))
	mac.Write([]byte("."))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// SignHMAC computes a `sha256=<hex>` HMAC-SHA256 signature over body.
func SignHMAC(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func decodeWebhookSecret(secret string) []byte {
	if strings.HasPrefix(secret, "whsec_") {
		raw := strings.TrimPrefix(secret, "whsec_")
		if dec, err := base64.StdEncoding.DecodeString(raw); err == nil && len(dec) > 0 {
			return dec
		}
		if dec, err := base64.RawStdEncoding.DecodeString(raw); err == nil && len(dec) > 0 {
			return dec
		}
	}
	return []byte(secret)
}

/* ───────────────────────── Deduplication Store ───────────────────────── */

// DedupeStore tracks processed webhook delivery IDs to prevent duplicate execution.
type DedupeStore interface {
	// Seen returns true if id was already recorded within ttl; otherwise records id and returns false.
	Seen(id string, ttl time.Duration) bool
	// Forget removes an ID (e.g. when a handler returns a retryable 5xx error).
	Forget(id string)
}

// MemoryDedupeStore is a concurrency-safe in-memory DedupeStore with TTL expiration.
type MemoryDedupeStore struct {
	mu      sync.Mutex
	entries map[string]time.Time
}

// NewMemoryDedupeStore constructs an in-memory delivery deduplication store.
func NewMemoryDedupeStore() *MemoryDedupeStore {
	return &MemoryDedupeStore{entries: make(map[string]time.Time)}
}

// Seen returns true if id has already been seen and has not expired.
func (s *MemoryDedupeStore) Seen(id string, ttl time.Duration) bool {
	if id == "" {
		return false
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if exp, ok := s.entries[id]; ok && now.Before(exp) {
		return true
	}
	if len(s.entries) > 4096 {
		for k, exp := range s.entries {
			if !now.Before(exp) {
				delete(s.entries, k)
			}
		}
	}
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	s.entries[id] = now.Add(ttl)
	return false
}

// Forget removes a delivery ID from the store so a retry can be processed.
func (s *MemoryDedupeStore) Forget(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	delete(s.entries, id)
	s.mu.Unlock()
}

/* ───────────────────────── Incoming VerifyGuard ───────────────────────── */

// VerifyConfig configures incoming webhook signature verification, replay protection,
// and delivery deduplication for VerifyGuard (NestJS @VerifyWebhook equivalent).
type VerifyConfig struct {
	// Secrets holds one or more signing secrets (supports zero-downtime key rotation).
	Secrets []string
	// SignatureHeader overrides the HMAC header when not using Standard Webhooks
	// (defaults to checking webhook-signature, X-Hub-Signature-256, X-Webhook-Signature).
	SignatureHeader string
	// Tolerance is the maximum allowed clock skew on webhook-timestamp (default 5m).
	// Set to a negative duration to disable timestamp tolerance checks.
	Tolerance time.Duration
	// Dedupe enables replay deduplication by delivery ID (webhook-id / X-GitHub-Delivery / X-Delivery-ID).
	Dedupe DedupeStore
	// DedupeTTL is how long delivery IDs are remembered (default 10m).
	DedupeTTL time.Duration
	// MaxBodyBytes bounds raw body buffering if forest.RawBody middleware was not registered (default 5MB).
	MaxBodyBytes int64
}

// VerifyGuard verifies incoming webhook signatures against the raw request body,
// enforces timestamp replay protection (Standard Webhooks), and rejects duplicate deliveries.
func VerifyGuard(cfg VerifyConfig) forest.Guard {
	tol := cfg.Tolerance
	if tol == 0 {
		tol = 5 * time.Minute
	}
	dedupeTTL := cfg.DedupeTTL
	if dedupeTTL <= 0 {
		dedupeTTL = 10 * time.Minute
	}
	maxBody := cfg.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = 5 << 20
	}

	return forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
		if len(cfg.Secrets) == 0 {
			return false, forest.InternalServerError("webhook verification secret not configured")
		}

		raw := ctx.RawBody()
		if raw == nil && ctx.Request().Body != nil {
			limited := io.LimitReader(ctx.Request().Body, maxBody+1)
			buf, err := io.ReadAll(limited)
			_ = ctx.Request().Body.Close()
			if err != nil {
				return false, forest.BadRequest("failed to read webhook body: %v", err)
			}
			if int64(len(buf)) > maxBody {
				return false, forest.NewHTTPError(http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "webhook payload exceeds max size")
			}
			raw = buf
			ctx.Request().Body = io.NopCloser(bytes.NewReader(raw))
		}

		// 1. Standard Webhooks headers (webhook-id, webhook-timestamp, webhook-signature)
		stdID := strings.TrimSpace(ctx.Header("webhook-id"))
		stdTS := strings.TrimSpace(ctx.Header("webhook-timestamp"))
		stdSig := strings.TrimSpace(ctx.Header("webhook-signature"))
		if stdID != "" && stdTS != "" && stdSig != "" {
			tsInt, err := strconv.ParseInt(stdTS, 10, 64)
			if err != nil {
				return false, forest.Unauthorized("invalid webhook-timestamp")
			}
			if tol > 0 {
				diff := time.Since(time.Unix(tsInt, 0))
				if diff < 0 {
					diff = -diff
				}
				if diff > tol {
					return false, forest.Unauthorized("webhook timestamp outside allowed tolerance")
				}
			}
			if !verifyStandardSignatures(cfg.Secrets, stdID, tsInt, raw, stdSig) {
				return false, forest.Unauthorized("invalid webhook signature")
			}
			if cfg.Dedupe != nil && cfg.Dedupe.Seen(stdID, dedupeTTL) {
				return false, forest.Conflict("duplicate webhook delivery %q", stdID)
			}
			ctx.Set("webhook_id", stdID)
			return true, nil
		}

		// 2. Generic HMAC-SHA256 headers (X-Hub-Signature-256, X-Webhook-Signature, or custom)
		sig := ""
		if cfg.SignatureHeader != "" {
			sig = strings.TrimSpace(ctx.Header(cfg.SignatureHeader))
		} else {
			for _, h := range []string{"X-Hub-Signature-256", "X-Webhook-Signature", "X-Signature-256"} {
				if v := strings.TrimSpace(ctx.Header(h)); v != "" {
					sig = v
					break
				}
			}
		}
		if sig == "" {
			return false, forest.Unauthorized("missing webhook signature")
		}
		if !verifyGenericHMAC(cfg.Secrets, raw, sig) {
			return false, forest.Unauthorized("invalid webhook signature")
		}

		deliveryID := strings.TrimSpace(ctx.Header("X-GitHub-Delivery"))
		if deliveryID == "" {
			deliveryID = strings.TrimSpace(ctx.Header("X-Delivery-ID"))
		}
		if deliveryID != "" && cfg.Dedupe != nil && cfg.Dedupe.Seen(deliveryID, dedupeTTL) {
			return false, forest.Conflict("duplicate webhook delivery %q", deliveryID)
		}
		if deliveryID != "" {
			ctx.Set("webhook_id", deliveryID)
		}
		return true, nil
	})
}

// VerifyInterceptor verifies incoming webhook signatures like VerifyGuard, and
// automatically rolls back the DedupeStore entry if the downstream handler fails
// (allowing upstream senders to retry transient 5xx failures safely).
func VerifyInterceptor(cfg VerifyConfig) forest.Interceptor {
	guard := VerifyGuard(cfg)
	return forest.InterceptorFunc(func(ctx *forest.Ctx, next forest.HandlerFunc) error {
		ok, err := guard.CanActivate(ctx)
		if err != nil {
			return err
		}
		if !ok {
			return forest.Unauthorized("webhook verification failed")
		}
		err = next(ctx)
		if err != nil && cfg.Dedupe != nil {
			if id, ok := forest.GetAs[string](ctx, "webhook_id"); ok && id != "" {
				cfg.Dedupe.Forget(id)
			}
		}
		return err
	})
}

func verifyStandardSignatures(secrets []string, msgID string, ts int64, body []byte, header string) bool {
	parts := strings.Fields(header)
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		expected := SignStandard(secret, msgID, ts, body)
		for _, cand := range parts {
			if hmac.Equal([]byte(cand), []byte(expected)) {
				return true
			}
		}
	}
	return false
}

func verifyGenericHMAC(secrets []string, body []byte, sig string) bool {
	gotHex := strings.TrimPrefix(sig, "sha256=")
	gotBytes, err := hex.DecodeString(gotHex)
	if err != nil {
		return false
	}
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		if hmac.Equal(gotBytes, mac.Sum(nil)) {
			return true
		}
	}
	return false
}

/* ───────────────────────── Outgoing Webhook Dispatcher ───────────────────────── */

// OutgoingWebhook describes a signed outbound webhook delivery request.
type OutgoingWebhook struct {
	ID      string            // optional; auto-generated if empty (msg_<hex>)
	URL     string            // destination endpoint
	Event   string            // event name (sent in X-Webhook-Event)
	Secret  string            // overrides Dispatcher default secret if set
	Payload any               // marshaled as JSON (or sent directly if []byte)
	Headers map[string]string // extra headers
}

// DeliveryRecord captures the audit record of an outbound webhook dispatch.
type DeliveryRecord struct {
	ID         string    `json:"id"`
	URL        string    `json:"url"`
	Event      string    `json:"event"`
	Attempts   int       `json:"attempts"`
	StatusCode int       `json:"status_code"`
	Delivered  bool      `json:"delivered"`
	Error      string    `json:"error,omitempty"`
	Timestamp  time.Time `json:"timestamp"`
}

// DispatcherConfig configures the outgoing signed webhook Dispatcher.
type DispatcherConfig struct {
	Secret        string
	MaxRetries    int           // retries after initial attempt (default 3)
	InitialDelay  time.Duration // initial exponential backoff delay (default 100ms)
	Timeout       time.Duration // per-attempt HTTP timeout (default 10s)
	MaxHistory    int           // bounded delivery audit log size (default 500)
	HTTPClient    *http.Client
}

// Dispatcher delivers signed outgoing webhooks (Standard Webhooks + X-Webhook-Signature)
// with exponential backoff retries and bounded delivery audit history.
type Dispatcher struct {
	cfg     DispatcherConfig
	client  *http.Client
	mu      sync.RWMutex
	history []DeliveryRecord
}

// NewDispatcher constructs an outgoing webhook Dispatcher.
func NewDispatcher(cfg ...DispatcherConfig) *Dispatcher {
	c := DispatcherConfig{
		MaxRetries:   3,
		InitialDelay: 100 * time.Millisecond,
		Timeout:      10 * time.Second,
		MaxHistory:   500,
	}
	if len(cfg) > 0 {
		in := cfg[0]
		if in.Secret != "" {
			c.Secret = in.Secret
		}
		if in.MaxRetries > 0 {
			c.MaxRetries = in.MaxRetries
		}
		if in.InitialDelay > 0 {
			c.InitialDelay = in.InitialDelay
		}
		if in.Timeout > 0 {
			c.Timeout = in.Timeout
		}
		if in.MaxHistory > 0 {
			c.MaxHistory = in.MaxHistory
		}
		c.HTTPClient = in.HTTPClient
	}
	client := c.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: c.Timeout}
	}
	return &Dispatcher{cfg: c, client: client}
}

// Dispatch signs and delivers an outgoing webhook with retries on network/429/5xx failures.
func (d *Dispatcher) Dispatch(ctx context.Context, req OutgoingWebhook) (*DeliveryRecord, error) {
	if req.URL == "" {
		return nil, errors.New("webhook: destination URL is required")
	}
	var body []byte
	switch p := req.Payload.(type) {
	case []byte:
		body = p
	case string:
		body = []byte(p)
	default:
		var err error
		body, err = json.Marshal(p)
		if err != nil {
			return nil, fmt.Errorf("webhook: marshal payload: %w", err)
		}
	}

	msgID := req.ID
	if msgID == "" {
		var rnd [12]byte
		_, _ = rand.Read(rnd[:])
		msgID = "msg_" + hex.EncodeToString(rnd[:])
	}
	secret := req.Secret
	if secret == "" {
		secret = d.cfg.Secret
	}

	rec := DeliveryRecord{
		ID:        msgID,
		URL:       req.URL,
		Event:     req.Event,
		Timestamp: time.Now().UTC(),
	}

	var lastErr error
	delay := d.cfg.InitialDelay
	maxAttempts := d.cfg.MaxRetries + 1
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		rec.Attempts = attempt
		ts := time.Now().Unix()

		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, req.URL, bytes.NewReader(body))
		if err != nil {
			rec.Error = err.Error()
			d.record(rec)
			return &rec, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("webhook-id", msgID)
		httpReq.Header.Set("webhook-timestamp", strconv.FormatInt(ts, 10))
		if req.Event != "" {
			httpReq.Header.Set("X-Webhook-Event", req.Event)
		}
		if secret != "" {
			httpReq.Header.Set("webhook-signature", SignStandard(secret, msgID, ts, body))
			httpReq.Header.Set("X-Webhook-Signature", SignHMAC(secret, body))
		}
		for k, v := range req.Headers {
			httpReq.Header.Set(k, v)
		}

		resp, err := d.client.Do(httpReq)
		if err != nil {
			lastErr = err
		} else {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			rec.StatusCode = resp.StatusCode
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				rec.Delivered = true
				rec.Error = ""
				d.record(rec)
				return &rec, nil
			}
			lastErr = fmt.Errorf("webhook endpoint returned HTTP %d", resp.StatusCode)
			// Do not retry non-429 4xx client errors.
			if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
				break
			}
		}

		if attempt < maxAttempts {
			select {
			case <-ctx.Done():
				lastErr = ctx.Err()
				attempt = maxAttempts
			case <-time.After(delay):
				delay *= 2
			}
		}
	}

	if lastErr != nil {
		rec.Error = lastErr.Error()
	}
	d.record(rec)
	return &rec, lastErr
}

func (d *Dispatcher) record(rec DeliveryRecord) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.history) >= d.cfg.MaxHistory {
		copy(d.history, d.history[1:])
		d.history[len(d.history)-1] = rec
		return
	}
	d.history = append(d.history, rec)
}

// History returns a snapshot of recent outgoing webhook deliveries.
func (d *Dispatcher) History() []DeliveryRecord {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]DeliveryRecord, len(d.history))
	copy(out, d.history)
	return out
}
