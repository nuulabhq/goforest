package resilience

import (
	"bytes"
	"context"
	"errors"
	"math"
	"net/http"
	"strconv"
	"sync"

	"github.com/nuulabhq/goforest"
)

// Module creates a global Forest ResilienceModule providing *resilience.Registry
// in the DI container.
func Module(cfg Config) *forest.Module {
	reg := NewRegistry(cfg)
	return forest.NewModule("resilience").
		Global().
		Providers(forest.Value(reg))
}

// HTTPFallback handles a degraded HTTP response when a resilience policy fails.
type HTTPFallback func(ctx *forest.Ctx, err error) error

// Interceptor wraps a Forest HTTP route (or router/module/app) with a resilience
// Policy and translates resilience failures into native HTTP status codes:
//
//   - ErrTimeout -> 504 Gateway Timeout
//   - *CircuitOpenError -> 503 Service Unavailable + Retry-After header
//   - ErrBulkheadFull -> 503 Service Unavailable
//
// Each attempt executes against an isolated cloned *forest.Ctx with its own
// response buffer so timed-out, retried, or hedged handler goroutines can never
// race with the final response written to the client.
func Interceptor(policy *Policy, fallback ...HTTPFallback) forest.Interceptor {
	var fb HTTPFallback
	if len(fallback) > 0 {
		fb = fallback[0]
	}
	return forest.InterceptorFunc(func(ctx *forest.Ctx, next forest.HandlerFunc) error {
		return executeHTTP(ctx, policy, next, fb)
	})
}

// PresetInterceptor resolves a named preset from the app's *resilience.Registry
// at request time (so routes can reference presets configured in resilience.Module).
func PresetInterceptor(presetName string, fallback ...HTTPFallback) forest.Interceptor {
	var fb HTTPFallback
	if len(fallback) > 0 {
		fb = fallback[0]
	}
	return forest.InterceptorFunc(func(ctx *forest.Ctx, next forest.HandlerFunc) error {
		reg, err := forest.Resolve[*Registry](ctx.Container())
		if err != nil || reg == nil {
			return next(ctx)
		}
		policy, ok := reg.Get(presetName)
		if !ok || policy == nil {
			return next(ctx)
		}
		return executeHTTP(ctx, policy, next, fb)
	})
}

func executeHTTP(ctx *forest.Ctx, policy *Policy, next forest.HandlerFunc, fb HTTPFallback) error {
	if policy == nil {
		return next(ctx)
	}

	buf, err := Execute(ctx.Context(), policy, func(attemptCtx context.Context) (*attemptBuffer, error) {
		ab := newAttemptBuffer()
		cloned := ctx.CloneWith(ab, ctx.Request().WithContext(attemptCtx))
		hErr := next(cloned)
		return ab, hErr
	})

	if err == nil {
		if buf != nil {
			buf.commitTo(ctx.Response())
		}
		return nil
	}

	if fb != nil {
		return fb(ctx, err)
	}
	return mapResilienceHTTPError(ctx, err)
}

type attemptBuffer struct {
	mu       sync.Mutex
	hdr      http.Header
	status   int
	wroteHdr bool
	buf      bytes.Buffer
}

func newAttemptBuffer() *attemptBuffer {
	return &attemptBuffer{
		hdr:    make(http.Header),
		status: http.StatusOK,
	}
}

func (a *attemptBuffer) Header() http.Header {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hdr
}

func (a *attemptBuffer) WriteHeader(code int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.wroteHdr {
		a.status = code
		a.wroteHdr = true
	}
}

func (a *attemptBuffer) Write(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.wroteHdr {
		a.status = http.StatusOK
		a.wroteHdr = true
	}
	return a.buf.Write(p)
}

func (a *attemptBuffer) commitTo(dst http.ResponseWriter) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.wroteHdr && a.buf.Len() == 0 {
		return
	}
	dh := dst.Header()
	for k, vals := range a.hdr {
		dh[k] = append([]string(nil), vals...)
	}
	dst.WriteHeader(a.status)
	if a.buf.Len() > 0 {
		_, _ = dst.Write(a.buf.Bytes())
	}
}

func mapResilienceHTTPError(ctx *forest.Ctx, err error) error {
	var openErr *CircuitOpenError
	if errors.As(err, &openErr) {
		secs := int(math.Ceil(openErr.RetryAfter.Seconds()))
		if secs < 1 {
			secs = 1
		}
		ctx.SetHeader("Retry-After", strconv.Itoa(secs))
		return forest.ServiceUnavailable("%s", openErr.Error())
	}
	if errors.Is(err, ErrTimeout) {
		return forest.NewHTTPError(http.StatusGatewayTimeout, "GATEWAY_TIMEOUT", err.Error())
	}
	if errors.Is(err, ErrBulkheadFull) {
		ctx.SetHeader("Retry-After", "1")
		return forest.ServiceUnavailable("%s", err.Error())
	}
	return err
}
