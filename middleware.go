package forest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Recover catches panics in downstream handlers and converts them into 500 errors
// handled by the active ExceptionFilter chain.
func Recover(logger *slog.Logger) Middleware {
	return func(next HandlerFunc) HandlerFunc {
		return func(ctx *Ctx) (err error) {
			defer func() {
				if r := recover(); r != nil {
					if logger != nil {
						logger.Error("panic recovered",
							"panic", r,
							"method", ctx.Method(),
							"path", ctx.Path(),
							"request_id", ctx.RequestID(),
							"stack", string(debug.Stack()),
						)
					}
					err = InternalServerError("internal server error").WithCause(fmt.Errorf("panic: %v", r))
				}
			}()
			return next(ctx)
		}
	}
}

// RequestID ensures every request has an X-Request-ID header and stores it in Ctx.
func RequestID() Middleware {
	return func(next HandlerFunc) HandlerFunc {
		return func(ctx *Ctx) error {
			id := ctx.Header("X-Request-ID")
			if id == "" {
				var b [12]byte
				_, _ = rand.Read(b[:])
				id = hex.EncodeToString(b[:])
			}
			ctx.Set("request_id", id)
			ctx.SetHeader("X-Request-ID", id)
			return next(ctx)
		}
	}
}

// Logger emits structured slog entries for every completed HTTP request.
func Logger(logger *slog.Logger) Middleware {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next HandlerFunc) HandlerFunc {
		return func(ctx *Ctx) error {
			start := time.Now()
			err := next(ctx)
			dur := time.Since(start)
			status := ctx.StatusCode()
			if err != nil && !ctx.Written() {
				status = AsHTTPError(err).Status
			}
			attrs := []any{
				"method", ctx.Method(),
				"path", ctx.Path(),
				"status", status,
				"duration_ms", float64(dur.Microseconds()) / 1000.0,
				"bytes", ctx.BytesWritten(),
				"ip", ctx.ClientIP(),
			}
			if id := ctx.RequestID(); id != "" {
				attrs = append(attrs, "request_id", id)
			}
			if tid := ctx.Response().Header().Get("X-Trace-ID"); tid != "" {
				attrs = append(attrs, "trace_id", tid)
			}
			if status >= 500 {
				logger.ErrorContext(ctx.Context(), "http request", attrs...)
			} else if status >= 400 {
				logger.WarnContext(ctx.Context(), "http request", attrs...)
			} else {
				logger.InfoContext(ctx.Context(), "http request", attrs...)
			}
			return err
		}
	}
}

// CORSConfig configures Cross-Origin Resource Sharing headers.
type CORSConfig struct {
	AllowOrigins []string
	// AllowOriginFunc dynamically evaluates origins (e.g. wildcard subdomains like *.forest.dev).
	AllowOriginFunc  func(origin string) bool
	AllowMethods     []string
	AllowHeaders     []string
	ExposeHeaders    []string
	AllowCredentials bool
	MaxAge           time.Duration
}

// DefaultCORSConfig returns permissive CORS defaults suitable for development.
func DefaultCORSConfig() CORSConfig {
	return CORSConfig{
		AllowOrigins: []string{"*"},
		AllowMethods: []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "HEAD"},
		AllowHeaders: []string{"Origin", "Content-Type", "Accept", "Authorization", "X-API-Key", "X-Request-ID"},
		MaxAge:       12 * time.Hour,
	}
}

// CORS sets CORS headers and handles preflight OPTIONS requests.
func CORS(cfg CORSConfig) Middleware {
	if len(cfg.AllowMethods) == 0 {
		cfg.AllowMethods = DefaultCORSConfig().AllowMethods
	}
	if len(cfg.AllowHeaders) == 0 {
		cfg.AllowHeaders = DefaultCORSConfig().AllowHeaders
	}
	methodsStr := strings.Join(cfg.AllowMethods, ", ")
	headersStr := strings.Join(cfg.AllowHeaders, ", ")
	exposeStr := strings.Join(cfg.ExposeHeaders, ", ")
	maxAgeStr := ""
	if cfg.MaxAge > 0 {
		maxAgeStr = strconv.Itoa(int(cfg.MaxAge.Seconds()))
	}

	return func(next HandlerFunc) HandlerFunc {
		return func(ctx *Ctx) error {
			origin := ctx.Header("Origin")
			allowedOrigin := matchOrigin(origin, cfg.AllowOrigins)
			if allowedOrigin == "" && origin != "" && cfg.AllowOriginFunc != nil && cfg.AllowOriginFunc(origin) {
				allowedOrigin = origin
			}
			if allowedOrigin != "" {
				ctx.SetHeader("Access-Control-Allow-Origin", allowedOrigin)
				if allowedOrigin != "*" {
					ctx.AddHeader("Vary", "Origin")
				}
				if cfg.AllowCredentials && allowedOrigin != "*" {
					ctx.SetHeader("Access-Control-Allow-Credentials", "true")
				}
				if exposeStr != "" {
					ctx.SetHeader("Access-Control-Expose-Headers", exposeStr)
				}
			}

			if ctx.Method() == http.MethodOptions && origin != "" {
				ctx.SetHeader("Access-Control-Allow-Methods", methodsStr)
				ctx.SetHeader("Access-Control-Allow-Headers", headersStr)
				if maxAgeStr != "" {
					ctx.SetHeader("Access-Control-Max-Age", maxAgeStr)
				}
				return ctx.NoContent()
			}
			return next(ctx)
		}
	}
}

func matchOrigin(origin string, allowed []string) string {
	if len(allowed) == 0 {
		return ""
	}
	for _, a := range allowed {
		if a == "*" {
			return "*"
		}
		if origin != "" && strings.EqualFold(a, origin) {
			return origin
		}
	}
	return ""
}

// SecurityHeaders adds sensible default HTTP security response headers.
func SecurityHeaders() Middleware {
	const noSniff, deny, referrer, xss = "nosniff", "DENY", "strict-origin-when-cross-origin", "0"
	return func(next HandlerFunc) HandlerFunc {
		return func(ctx *Ctx) error {
			// Ordinary writers need independent, mutable header slices. Keep
			// the four values in one per-response allocation, with each
			// slice capped so appends never overwrite an adjacent value.
			if ctx.res.engine() == nil {
				h := ctx.res.Header()
				v := [4]string{noSniff, deny, referrer, xss}
				h["X-Content-Type-Options"] = v[0:1:1]
				h["X-Frame-Options"] = v[1:2:2]
				h["Referrer-Policy"] = v[2:3:3]
				h["X-Xss-Protection"] = v[3:4:4]
			} else {
				ctx.SetHeader("X-Content-Type-Options", noSniff)
				ctx.SetHeader("X-Frame-Options", deny)
				ctx.SetHeader("Referrer-Policy", referrer)
				ctx.SetHeader("X-XSS-Protection", xss)
			}
			return next(ctx)
		}
	}
}

// BodyLimit restricts request body size to maxBytes.
func BodyLimit(maxBytes int64) Middleware {
	return func(next HandlerFunc) HandlerFunc {
		return func(ctx *Ctx) error {
			if b := ctx.unbuilt(); b != nil && int64(len(b.Body)) <= maxBytes {
				return next(ctx) // already read in full
			}
			if ctx.Request().Body != nil {
				ctx.Request().Body = http.MaxBytesReader(ctx.Response(), ctx.Request().Body, maxBytes)
			}
			return next(ctx)
		}
	}
}

// Timeout attaches a context deadline to each request.
func Timeout(d time.Duration) Middleware {
	return func(next HandlerFunc) HandlerFunc {
		return func(ctx *Ctx) error {
			c, cancel := context.WithTimeout(ctx.Context(), d)
			defer cancel()
			ctx.WithContext(c)
			return next(ctx)
		}
	}
}

// RateLimitConfig configures fixed/sliding token-bucket rate limiting.
type RateLimitConfig struct {
	// Requests is the maximum number of requests allowed per Window.
	Requests int
	// Window is the refill interval (e.g. time.Minute).
	Window time.Duration
	// KeyFunc extracts the rate-limit bucket key (defaults to ClientIP).
	KeyFunc func(ctx *Ctx) string
}

type rateBucket struct {
	tokens     float64
	lastRefill time.Time
}

// RateLimit enforces a per-key token bucket rate limit and sets X-RateLimit-* headers.
func RateLimit(cfg RateLimitConfig) Middleware {
	if cfg.Requests <= 0 {
		cfg.Requests = 100
	}
	if cfg.Window <= 0 {
		cfg.Window = time.Minute
	}
	if cfg.KeyFunc == nil {
		cfg.KeyFunc = func(ctx *Ctx) string { return ctx.ClientIP() }
	}
	refillRate := float64(cfg.Requests) / cfg.Window.Seconds()
	var (
		mu      sync.Mutex
		buckets = make(map[string]*rateBucket)
	)

	return func(next HandlerFunc) HandlerFunc {
		return func(ctx *Ctx) error {
			key := cfg.KeyFunc(ctx)
			now := time.Now()

			mu.Lock()
			b, ok := buckets[key]
			if !ok {
				b = &rateBucket{tokens: float64(cfg.Requests), lastRefill: now}
				buckets[key] = b
			} else {
				elapsed := now.Sub(b.lastRefill).Seconds()
				b.tokens += elapsed * refillRate
				if b.tokens > float64(cfg.Requests) {
					b.tokens = float64(cfg.Requests)
				}
				b.lastRefill = now
			}
			allowed := b.tokens >= 1.0
			if allowed {
				b.tokens -= 1.0
			}
			remaining := int(b.tokens)
			mu.Unlock()

			ctx.SetHeader("X-RateLimit-Limit", strconv.Itoa(cfg.Requests))
			ctx.SetHeader("X-RateLimit-Remaining", strconv.Itoa(remaining))
			if !allowed {
				ctx.SetHeader("Retry-After", strconv.Itoa(int(cfg.Window.Seconds())))
				return TooManyRequests("rate limit exceeded")
			}
			return next(ctx)
		}
	}
}
