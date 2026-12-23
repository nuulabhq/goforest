package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/trace"
)

// Common MCP authorization errors.
var (
	ErrUnauthenticated   = errors.New("mcp: authentication required")
	ErrInsufficientScope = errors.New("mcp: insufficient scope")
	ErrForbidden         = errors.New("mcp: forbidden")
)

// TokenInfo re-exports the official MCP SDK bearer token info struct.
type TokenInfo = sdkauth.TokenInfo

// TokenVerifier re-exports the official MCP SDK bearer token verifier signature.
type TokenVerifier = sdkauth.TokenVerifier

// ExecutionContext carries per-call metadata (authenticated token info, headers,
// progress reporting, and MCP method/target details) into MCP handlers, guards,
// and interceptors.
type ExecutionContext struct {
	Method        string
	Name          string
	URI           string
	Session       *sdk.ServerSession
	ProgressToken any
	TokenInfo     *TokenInfo
	Headers       http.Header
	User          any
	Params        map[string]string
}

type execCtxKey struct{}

// FromContext returns the active MCP ExecutionContext from ctx, if present.
func FromContext(ctx context.Context) *ExecutionContext {
	if ctx == nil {
		return nil
	}
	if ec, ok := ctx.Value(execCtxKey{}).(*ExecutionContext); ok {
		return ec
	}
	return nil
}

// WithExecutionContext attaches an ExecutionContext to ctx.
func WithExecutionContext(ctx context.Context, ec *ExecutionContext) context.Context {
	return context.WithValue(ctx, execCtxKey{}, ec)
}

// ReportProgress sends an MCP notifications/progress update to the connected
// client if the request included a progressToken. If no progressToken was
// supplied or no active session exists, it is a safe no-op returning nil.
func (ec *ExecutionContext) ReportProgress(ctx context.Context, progress, total float64, message string) error {
	if ec == nil || ec.Session == nil || ec.ProgressToken == nil {
		return nil
	}
	return ec.Session.NotifyProgress(ctx, &sdk.ProgressNotificationParams{
		ProgressToken: ec.ProgressToken,
		Progress:      progress,
		Total:         total,
		Message:       message,
	})
}

// ReportProgress is a convenience helper that reports progress using the
// ExecutionContext stored in ctx.
func ReportProgress(ctx context.Context, progress, total float64, message string) error {
	return FromContext(ctx).ReportProgress(ctx, progress, total, message)
}

// UserID returns the authenticated user identifier from TokenInfo, if present.
func (ec *ExecutionContext) UserID() string {
	if ec == nil || ec.TokenInfo == nil {
		return ""
	}
	return ec.TokenInfo.UserID
}

// HasScope reports whether the authenticated token grants the given OAuth scope.
func (ec *ExecutionContext) HasScope(scope string) bool {
	if ec == nil || ec.TokenInfo == nil {
		return false
	}
	return slices.Contains(ec.TokenInfo.Scopes, scope)
}

// HasAllScopes reports whether the authenticated token grants every listed scope.
func (ec *ExecutionContext) HasAllScopes(scopes ...string) bool {
	for _, s := range scopes {
		if !ec.HasScope(s) {
			return false
		}
	}
	return true
}

// Guard authorizes an MCP tool, resource, or prompt invocation before execution.
// Returning a non-nil error aborts the invocation and returns the error.
type Guard func(ctx context.Context, ec *ExecutionContext) error

// Interceptor wraps an MCP tool, resource, or prompt invocation (for logging,
// metrics, caching, error mapping, or result transformation).
type Interceptor func(ctx context.Context, ec *ExecutionContext, next func(context.Context) (any, error)) (any, error)

// RequireAuthenticated returns a Guard that rejects calls without a verified TokenInfo or User.
func RequireAuthenticated() Guard {
	return func(_ context.Context, ec *ExecutionContext) error {
		if ec == nil || (ec.TokenInfo == nil && ec.User == nil) {
			return ErrUnauthenticated
		}
		return nil
	}
}

// RequireScopes returns a Guard that verifies the caller's token includes all required scopes.
func RequireScopes(scopes ...string) Guard {
	req := append([]string(nil), scopes...)
	return func(_ context.Context, ec *ExecutionContext) error {
		if len(req) == 0 {
			return nil
		}
		if ec == nil || ec.TokenInfo == nil {
			return fmt.Errorf("%w: missing token for scopes %s", ErrUnauthenticated, strings.Join(req, ", "))
		}
		for _, s := range req {
			if !ec.HasScope(s) {
				return fmt.Errorf("%w: requires scope %q", ErrInsufficientScope, s)
			}
		}
		return nil
	}
}

// FromForestGuard adapts a standard forest.Guard so HTTP route guards (RBAC,
// API keys, custom policies) can protect MCP tools, resources, and prompts.
func FromForestGuard(g forest.Guard) Guard {
	return func(ctx context.Context, ec *ExecutionContext) error {
		if g == nil {
			return nil
		}
		req := httptest.NewRequest(http.MethodPost, "/mcp", nil).WithContext(ctx)
		if ec != nil && ec.Headers != nil {
			req.Header = ec.Headers.Clone()
		}
		fc := forest.NewCtx(httptest.NewRecorder(), req)
		if ec != nil {
			if ec.User != nil {
				fc.Set("user", ec.User)
			} else if ec.TokenInfo != nil {
				fc.Set("user", ec.TokenInfo)
			}
			fc.Set("mcp.method", ec.Method)
			fc.Set("mcp.name", ec.Name)
			fc.Set("mcp.uri", ec.URI)
		}
		ok, err := g.CanActivate(fc)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrForbidden, err)
		}
		if !ok {
			return ErrForbidden
		}
		if ec != nil {
			if u, exists := fc.Get("user"); exists && u != nil {
				ec.User = u
			}
		}
		return nil
	}
}

// NewStdioLogger returns a structured slog.Logger that strictly writes to stderr
// (never stdout), preventing diagnostic logs from corrupting MCP JSON-RPC frames
// when serving over stdio.
func NewStdioLogger(opts ...*slog.HandlerOptions) *slog.Logger {
	return NewStdioLoggerTo(os.Stderr, opts...)
}

// NewStdioLoggerTo creates a JSON/text stdio-safe slog.Logger writing to w (defaults to os.Stderr).
func NewStdioLoggerTo(w io.Writer, opts ...*slog.HandlerOptions) *slog.Logger {
	if w == nil {
		w = os.Stderr
	}
	var ho *slog.HandlerOptions
	if len(opts) > 0 {
		ho = opts[0]
	}
	return slog.New(slog.NewTextHandler(w, ho))
}

func runGuardChain(ctx context.Context, ec *ExecutionContext, guards ...Guard) error {
	for _, g := range guards {
		if g == nil {
			continue
		}
		if err := g(ctx, ec); err != nil {
			return err
		}
	}
	return nil
}

func runInterceptorChain(ctx context.Context, ec *ExecutionContext, interceptors []Interceptor, final func(context.Context) (any, error)) (any, error) {
	if len(interceptors) == 0 {
		return final(ctx)
	}
	idx := 0
	var next func(context.Context) (any, error)
	next = func(c context.Context) (any, error) {
		for idx < len(interceptors) && interceptors[idx] == nil {
			idx++
		}
		if idx >= len(interceptors) {
			return final(c)
		}
		ic := interceptors[idx]
		idx++
		return ic(c, ec, next)
	}
	return next(ctx)
}

func extractExecutionContext(ctx context.Context, method string, req sdk.Request) *ExecutionContext {
	ec := &ExecutionContext{
		Method: method,
	}
	if req != nil {
		if ss, ok := req.GetSession().(*sdk.ServerSession); ok {
			ec.Session = ss
		}
		if extra := req.GetExtra(); extra != nil {
			ec.TokenInfo = extra.TokenInfo
			ec.Headers = extra.Header
		}
		switch p := req.GetParams().(type) {
		case *sdk.CallToolParamsRaw:
			ec.Name = p.Name
			ec.ProgressToken = p.GetProgressToken()
		case *sdk.ReadResourceParams:
			ec.URI = p.URI
			ec.Name = p.URI
			ec.ProgressToken = p.GetProgressToken()
		case *sdk.GetPromptParams:
			ec.Name = p.Name
			ec.ProgressToken = p.GetProgressToken()
		}
	}
	if ec.TokenInfo == nil {
		if ti := sdkauth.TokenInfoFromContext(ctx); ti != nil {
			ec.TokenInfo = ti
		}
	}
	return ec
}

func (s *Server) serverMiddleware() sdk.Middleware {
	return func(next sdk.MethodHandler) sdk.MethodHandler {
		return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
			ec := extractExecutionContext(ctx, method, req)
			// Merge test-injected context values (e.g. from NewTestClient) if absent on wire.
			if existing := FromContext(ctx); existing != nil {
				if ec.TokenInfo == nil {
					ec.TokenInfo = existing.TokenInfo
				}
				if ec.Headers == nil {
					ec.Headers = existing.Headers
				}
				if ec.User == nil {
					ec.User = existing.User
				}
			}
			// Also merge server-level default context hook (used by in-memory TestClient).
			s.mu.RLock()
			hook := s.contextHook
			guards := append([]Guard(nil), s.guards...)
			interceptors := append([]Interceptor(nil), s.interceptors...)
			s.mu.RUnlock()

			if hook != nil {
				hook(ec)
			}
			ctx = WithExecutionContext(ctx, ec)

			isAction := method == "tools/call" || method == "resources/read" || method == "prompts/get"
			if !isAction {
				return next(ctx, method, req)
			}

			var span *trace.Span
			if trace.Enabled(ctx) {
				attrs := map[string]any{
					"mcp.method": method,
					"mcp.name":   ec.Name,
				}
				if ec.URI != "" {
					attrs["mcp.uri"] = ec.URI
				}
				if uid := ec.UserID(); uid != "" {
					attrs["mcp.user_id"] = uid
				}
				ctx, span = trace.Start(ctx, trace.KindTool, "mcp."+method+":"+ec.Name, trace.WithAttrs(attrs))
			}

			run := func(c context.Context) (any, error) {
				if err := runGuardChain(c, ec, guards...); err != nil {
					return nil, err
				}
				return next(c, method, req)
			}

			out, err := runInterceptorChain(ctx, ec, interceptors, run)
			if span != nil {
				span.End(err)
			}
			if err != nil {
				return nil, err
			}
			if res, ok := out.(sdk.Result); ok {
				return res, nil
			}
			return nil, nil
		}
	}
}
