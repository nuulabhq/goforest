// Package idempotency implements IETF Idempotency-Key deduplication for Forest
// HTTP routes, GraphQL mutations, and microservice/event handlers
// (NestJS @nestjs/idempotency equivalent).
//
// Features:
//   - Atomic in-flight locking (concurrent duplicate requests receive 409 Conflict)
//   - SHA-256 request fingerprinting (reusing a key with a different payload returns 422)
//   - Exact HTTP status, header, and body replay with `Idempotent-Replayed: true`
//   - Optional AES-256-GCM receipt encryption for sensitive payment/order payloads
//   - Pluggable Memory, Redis, and SQL stores with TTL expiration
//   - Generic Once[T] helper for GraphQL mutations and message/event deduplication
package idempotency

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nuulabhq/goforest"
)

// Common idempotency errors.
var (
	ErrMissingKey          = errors.New("idempotency: Idempotency-Key header is required")
	ErrRequestInFlight     = errors.New("idempotency: a request with this Idempotency-Key is already in progress")
	ErrFingerprintMismatch = errors.New("idempotency: Idempotency-Key was previously used with a different request payload")
)

// Status represents the lifecycle state of an idempotency record.
type Status string

const (
	StatusInFlight  Status = "in_flight"
	StatusCompleted Status = "completed"
)

// Record holds the stored state and cached receipt of an idempotent operation.
type Record struct {
	Key         string              `json:"key"`
	Fingerprint string              `json:"fingerprint"`
	Status      Status              `json:"status"`
	StatusCode  int                 `json:"status_code,omitempty"`
	Headers     map[string][]string `json:"headers,omitempty"`
	Body        []byte              `json:"body,omitempty"`
	Encrypted   bool                `json:"encrypted,omitempty"`
	CreatedAt   time.Time           `json:"created_at"`
	ExpiresAt   time.Time           `json:"expires_at"`
}

// Store persists idempotency locks and completed receipts across requests/instances.
type Store interface {
	// Acquire attempts to atomically lock key as StatusInFlight for lockTTL.
	// If key already exists and has not expired, Acquire returns (existingRecord, false, nil).
	// If key was newly acquired, Acquire returns (nil, true, nil).
	Acquire(ctx context.Context, key, fingerprint string, lockTTL time.Duration) (existing *Record, acquired bool, err error)

	// Complete stores the completed response receipt for key with responseTTL.
	Complete(ctx context.Context, rec *Record, responseTTL time.Duration) error

	// Release deletes an in-flight lock (used when a handler fails with a retryable 5xx error).
	Release(ctx context.Context, key string) error
}

// Config configures the Forest idempotency interceptor and DI module.
type Config struct {
	// Store persists locks and receipts (defaults to NewMemoryStore()).
	Store Store
	// Header is the HTTP header carrying the client's key (defaults to "Idempotency-Key").
	Header string
	// RequireKey returns 400 Bad Request when a mutating request omits the header.
	RequireKey bool
	// Methods lists HTTP methods subject to idempotency (defaults to POST, PUT, PATCH, DELETE).
	Methods []string
	// LockTTL is how long an in-flight lock is held before expiring (defaults to 30s).
	LockTTL time.Duration
	// ResponseTTL is how long completed receipts are retained (defaults to 24h).
	ResponseTTL time.Duration
	// CacheServerErrors caches 5xx responses too when true (default false: 5xx releases the lock so clients can retry).
	CacheServerErrors bool
	// ScopeKey optionally scopes keys per tenant/user (e.g., returning userID + ":" + rawKey).
	ScopeKey func(ctx *forest.Ctx, rawKey string) string
	// EncryptionKey, when set to a 16-, 24-, or 32-byte key (AES-128/192/256-GCM),
	// transparently encrypts stored receipt bodies at rest.
	EncryptionKey []byte
}

func (c Config) normalized() Config {
	if c.Store == nil {
		c.Store = NewMemoryStore()
	}
	if c.Header == "" {
		c.Header = "Idempotency-Key"
	}
	if len(c.Methods) == 0 {
		c.Methods = []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	}
	if c.LockTTL <= 0 {
		c.LockTTL = 30 * time.Second
	}
	if c.ResponseTTL <= 0 {
		c.ResponseTTL = 24 * time.Hour
	}
	return c
}

// Module creates a global Forest IdempotencyModule providing the configured Store
// and *Service in the DI container.
func Module(cfg Config) *forest.Module {
	nc := cfg.normalized()
	svc := NewService(nc)
	return forest.NewModule("idempotency").
		Global().
		Providers(
			forest.Value[Store](nc.Store),
			forest.Value(svc),
		)
}

// Service exposes idempotency helpers for HTTP, GraphQL, and microservice handlers.
type Service struct {
	cfg Config
}

// NewService creates a Service from Config.
func NewService(cfg Config) *Service {
	return &Service{cfg: cfg.normalized()}
}

// Store returns the underlying idempotency Store.
func (s *Service) Store() Store { return s.cfg.Store }

// Interceptor returns a Forest HTTP Interceptor enforcing IETF Idempotency-Key semantics.
func (s *Service) Interceptor() forest.Interceptor {
	return Interceptor(s.cfg)
}

// Interceptor creates a Forest HTTP Interceptor enforcing IETF Idempotency-Key semantics:
//   - Missing key (when RequireKey is true) -> 400 Bad Request
//   - Concurrent duplicate in-flight -> 409 Conflict + Retry-After: 1
//   - Payload fingerprint mismatch -> 422 Unprocessable Entity
//   - Completed duplicate -> replays exact status, headers, body + `Idempotent-Replayed: true`
func Interceptor(cfg Config) forest.Interceptor {
	return interceptor(cfg, nil)
}

// ScopedInterceptor requires an authenticated scope and a single key for
// each configured write method. It fingerprints the request URI including
// query parameters, caps input at 1 MiB and stores only representation
// headers for replay. Use with forest.Idempotent. Scope must distinguish
// all principals that must not see each other's response bodies.
func (s *Service) ScopedInterceptor(scope func(*forest.Ctx) string) forest.Interceptor {
	if s == nil || scope == nil {
		panic("idempotency: missing service or scope resolver")
	}
	cfg := s.cfg
	cfg.RequireKey = true
	return interceptor(cfg, scope)
}

func interceptor(cfg Config, scope func(*forest.Ctx) string) forest.Interceptor {
	c := cfg.normalized()
	methodSet := make(map[string]bool, len(c.Methods))
	for _, m := range c.Methods {
		methodSet[strings.ToUpper(m)] = true
	}

	return forest.InterceptorFunc(func(ctx *forest.Ctx, next forest.HandlerFunc) error {
		if !methodSet[strings.ToUpper(ctx.Method())] {
			return next(ctx)
		}

		rawKey := strings.TrimSpace(ctx.Header(c.Header))
		if rawKey == "" {
			if c.RequireKey {
				return forest.BadRequest("%s", ErrMissingKey.Error())
			}
			return next(ctx)
		}

		key := rawKey
		if c.ScopeKey != nil {
			key = c.ScopeKey(ctx, rawKey)
		}

		req := ctx.Request()
		target := ctx.Path()
		if scope != nil {
			if len(req.Header.Values(c.Header)) != 1 || len(rawKey) > 256 {
				return forest.BadRequest("expected one idempotency key of at most 256 bytes")
			}
			principal := scope(ctx)
			if strings.TrimSpace(principal) == "" {
				return forest.Unauthorized("missing idempotency scope")
			}
			// Length prefix each field so a user-supplied key cannot alter
			// the scope, even when either value contains a separator.
			hash := sha256.New()
			for _, part := range []string{principal, key, rawKey} {
				fmt.Fprintf(hash, "%d:%s", len(part), part)
			}
			key = "scoped:" + hex.EncodeToString(hash.Sum(nil))
			target = req.URL.RequestURI()
			if req.Body != nil {
				req.Body = http.MaxBytesReader(ctx.Response(), req.Body, 1<<20)
			}
		}
		body, err := readAndRestoreBody(req)
		if err != nil {
			var limit *http.MaxBytesError
			if errors.As(err, &limit) {
				return forest.NewHTTPError(http.StatusRequestEntityTooLarge, "body_too_large", "request body too large")
			}
			return forest.BadRequest("cannot read request body").WithCause(err)
		}
		fp := computeFingerprint(ctx.Method(), target, body)

		existing, acquired, err := c.Store.Acquire(ctx.Context(), key, fp, c.LockTTL)
		if err != nil {
			return err
		}

		if !acquired {
			if existing == nil {
				return errors.New("idempotency: missing receipt for occupied key")
			}
			if existing.Fingerprint != "" && existing.Fingerprint != fp {
				return forest.NewHTTPError(http.StatusUnprocessableEntity, "IDEMPOTENCY_FINGERPRINT_MISMATCH", ErrFingerprintMismatch.Error())
			}
			if existing.Status == StatusInFlight {
				ctx.SetHeader("Retry-After", "1")
				return forest.Conflict("%s", ErrRequestInFlight.Error())
			}
			// Replay cached receipt.
			replayBody := existing.Body
			if existing.Encrypted {
				dec, derr := decryptBytes(c.EncryptionKey, replayBody)
				if derr != nil {
					return fmt.Errorf("idempotency: decrypt receipt: %w", derr)
				}
				replayBody = dec
			}
			for k, vals := range existing.Headers {
				for _, v := range vals {
					ctx.AddHeader(k, v)
				}
			}
			ctx.SetHeader("Idempotent-Replayed", "true")
			status := existing.StatusCode
			if status == 0 {
				status = http.StatusOK
			}
			w := ctx.Response()
			w.WriteHeader(status)
			_, werr := w.Write(replayBody)
			return werr
		}

		// Capture response while passing through to client.
		var capRW *captureResponseWriter
		ctx.WrapResponseWriter(func(w http.ResponseWriter) http.ResponseWriter {
			capRW = &captureResponseWriter{ResponseWriter: w, status: http.StatusOK}
			return capRW
		})

		handlerErr := next(ctx)
		if handlerErr != nil {
			var httpErr *forest.HTTPError
			if errors.As(handlerErr, &httpErr) && httpErr.Status < 500 {
				// Deterministic 4xx client error: cache its JSON error payload.
				errBody, _ := json.Marshal(map[string]any{"error": httpErr.Message, "status": httpErr.Status})
				storeBody := errBody
				encrypted := false
				if len(c.EncryptionKey) > 0 {
					enc, eerr := encryptBytes(c.EncryptionKey, storeBody)
					if eerr != nil {
						return fmt.Errorf("idempotency: encrypt error receipt: %w", eerr)
					}
					storeBody = enc
					encrypted = true
				}
				_ = c.Store.Complete(ctx.Context(), &Record{
					Key:         key,
					Fingerprint: fp,
					Status:      StatusCompleted,
					StatusCode:  httpErr.Status,
					Headers:     map[string][]string{"Content-Type": {"application/json"}},
					Body:        storeBody,
					Encrypted:   encrypted,
					CreatedAt:   time.Now().UTC(),
				}, c.ResponseTTL)
				return handlerErr
			}
			// Transient or 5xx error: release lock so caller can retry safely.
			_ = c.Store.Release(ctx.Context(), key)
			return handlerErr
		}

		status := http.StatusOK
		var respBody []byte
		headers := make(map[string][]string)
		if capRW != nil {
			status = capRW.status
			respBody = capRW.buf.Bytes()
			for k, vals := range capRW.Header() {
				lk := strings.ToLower(k)
				if scope != nil && lk != "content-type" && lk != "content-language" && lk != "location" && lk != "etag" && lk != "last-modified" {
					continue
				}
				if lk == "content-length" || lk == "date" || lk == "connection" {
					continue
				}
				headers[k] = append([]string(nil), vals...)
			}
		}

		if status >= 500 && !c.CacheServerErrors {
			_ = c.Store.Release(ctx.Context(), key)
			return nil
		}

		storeBody := respBody
		encrypted := false
		if len(c.EncryptionKey) > 0 {
			enc, eerr := encryptBytes(c.EncryptionKey, storeBody)
			if eerr != nil {
				_ = c.Store.Release(ctx.Context(), key)
				return fmt.Errorf("idempotency: encrypt receipt: %w", eerr)
			}
			storeBody = enc
			encrypted = true
		}

		_ = c.Store.Complete(ctx.Context(), &Record{
			Key:         key,
			Fingerprint: fp,
			Status:      StatusCompleted,
			StatusCode:  status,
			Headers:     headers,
			Body:        storeBody,
			Encrypted:   encrypted,
			CreatedAt:   time.Now().UTC(),
		}, c.ResponseTTL)
		return nil
	})
}

// Once executes fn at most once for the given idempotency key and input fingerprint
// (ideal for GraphQL mutations, microservice RPC handlers, and event consumers).
// Subsequent calls with the same key return the cached JSON-serialized result T.
func Once[T any](
	ctx context.Context,
	store Store,
	key string,
	input any,
	ttl time.Duration,
	fn func(context.Context) (T, error),
	encryptionKey ...[]byte,
) (val T, replayed bool, err error) {
	if store == nil {
		res, ferr := fn(ctx)
		return res, false, ferr
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	var encKey []byte
	if len(encryptionKey) > 0 {
		encKey = encryptionKey[0]
	}

	inputBytes, _ := json.Marshal(input)
	fp := computeFingerprint("ONCE", key, inputBytes)

	existing, acquired, err := store.Acquire(ctx, key, fp, 30*time.Second)
	if err != nil {
		return val, false, err
	}
	if !acquired && existing != nil {
		if existing.Fingerprint != "" && existing.Fingerprint != fp {
			return val, false, ErrFingerprintMismatch
		}
		if existing.Status == StatusInFlight {
			return val, false, ErrRequestInFlight
		}
		raw := existing.Body
		if existing.Encrypted && len(encKey) > 0 {
			raw, err = decryptBytes(encKey, raw)
			if err != nil {
				return val, false, err
			}
		}
		if uerr := json.Unmarshal(raw, &val); uerr != nil {
			return val, false, fmt.Errorf("idempotency: decode cached result: %w", uerr)
		}
		return val, true, nil
	}

	res, fnErr := fn(ctx)
	if fnErr != nil {
		_ = store.Release(ctx, key)
		return val, false, fnErr
	}

	raw, merr := json.Marshal(res)
	if merr != nil {
		_ = store.Release(ctx, key)
		return res, false, merr
	}
	encrypted := false
	if len(encKey) > 0 {
		enc, eerr := encryptBytes(encKey, raw)
		if eerr != nil {
			_ = store.Release(ctx, key)
			return res, false, eerr
		}
		raw = enc
		encrypted = true
	}

	_ = store.Complete(ctx, &Record{
		Key:         key,
		Fingerprint: fp,
		Status:      StatusCompleted,
		StatusCode:  http.StatusOK,
		Body:        raw,
		Encrypted:   encrypted,
		CreatedAt:   time.Now().UTC(),
	}, ttl)
	return res, false, nil
}

type captureResponseWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
	buf    bytes.Buffer
}

func (w *captureResponseWriter) WriteHeader(code int) {
	if !w.wrote {
		w.status = code
		w.wrote = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *captureResponseWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.status = http.StatusOK
		w.wrote = true
	}
	w.buf.Write(p)
	return w.ResponseWriter.Write(p)
}

func (w *captureResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func readAndRestoreBody(r *http.Request) ([]byte, error) {
	if r == nil || r.Body == nil {
		return nil, nil
	}
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	// Preserve the original closer for in-process callers.
	r.Body = struct {
		io.Reader
		io.Closer
	}{bytes.NewReader(b), r.Body}
	return b, nil
}

func computeFingerprint(method, path string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(strings.ToUpper(method)))
	h.Write([]byte{0})
	h.Write([]byte(path))
	h.Write([]byte{0})
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

func encryptBytes(key, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	sealed := gcm.Seal(nonce, nonce, plaintext, nil)
	encoded := make([]byte, base64.StdEncoding.EncodedLen(len(sealed)))
	base64.StdEncoding.Encode(encoded, sealed)
	return encoded, nil
}

func decryptBytes(key, ciphertext []byte) ([]byte, error) {
	raw := make([]byte, base64.StdEncoding.DecodedLen(len(ciphertext)))
	n, err := base64.StdEncoding.Decode(raw, ciphertext)
	if err != nil {
		return nil, err
	}
	raw = raw[:n]
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	ns := gcm.NonceSize()
	if len(raw) < ns {
		return nil, errors.New("ciphertext too short")
	}
	return gcm.Open(nil, raw[:ns], raw[ns:], nil)
}
