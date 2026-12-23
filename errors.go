package forest

import (
	"errors"
	"fmt"
	"net/http"
)

// HTTPError represents a structured HTTP error response (NestJS / RFC 7807 style).
// Returning an *HTTPError from any handler, guard, pipe, or interceptor is
// automatically formatted by the active ExceptionFilter.
type HTTPError struct {
	Status  int    `json:"status"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Details any    `json:"details,omitempty"`
	Err     error  `json:"-"`
}

func (e *HTTPError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	return http.StatusText(e.Status)
}

func (e *HTTPError) Unwrap() error { return e.Err }

// WithDetails attaches structured detail metadata to the error and returns it.
func (e *HTTPError) WithDetails(details any) *HTTPError {
	cp := *e
	cp.Details = details
	return &cp
}

// WithCause wraps an underlying error without exposing internal details to clients.
func (e *HTTPError) WithCause(err error) *HTTPError {
	cp := *e
	cp.Err = err
	return &cp
}

// WithCode overrides the machine-readable error code.
func (e *HTTPError) WithCode(code string) *HTTPError {
	cp := *e
	cp.Code = code
	return &cp
}

// NewHTTPError constructs a structured HTTP error.
func NewHTTPError(status int, code, message string) *HTTPError {
	if message == "" {
		message = http.StatusText(status)
	}
	if code == "" {
		code = statusCodeKey(status)
	}
	return &HTTPError{
		Status:  status,
		Code:    code,
		Message: message,
	}
}

func BadRequest(msg string, args ...any) *HTTPError {
	return NewHTTPError(http.StatusBadRequest, "bad_request", formatMsg(msg, args...))
}

func Unauthorized(msg string, args ...any) *HTTPError {
	return NewHTTPError(http.StatusUnauthorized, "unauthorized", formatMsg(msg, args...))
}

func Forbidden(msg string, args ...any) *HTTPError {
	return NewHTTPError(http.StatusForbidden, "forbidden", formatMsg(msg, args...))
}

func NotFound(msg string, args ...any) *HTTPError {
	return NewHTTPError(http.StatusNotFound, "not_found", formatMsg(msg, args...))
}

func MethodNotAllowed(msg string, args ...any) *HTTPError {
	return NewHTTPError(http.StatusMethodNotAllowed, "method_not_allowed", formatMsg(msg, args...))
}

func Conflict(msg string, args ...any) *HTTPError {
	return NewHTTPError(http.StatusConflict, "conflict", formatMsg(msg, args...))
}

func UnprocessableEntity(msg string, args ...any) *HTTPError {
	return NewHTTPError(http.StatusUnprocessableEntity, "unprocessable_entity", formatMsg(msg, args...))
}

func TooManyRequests(msg string, args ...any) *HTTPError {
	return NewHTTPError(http.StatusTooManyRequests, "too_many_requests", formatMsg(msg, args...))
}

func InternalServerError(msg string, args ...any) *HTTPError {
	return NewHTTPError(http.StatusInternalServerError, "internal_error", formatMsg(msg, args...))
}

func ServiceUnavailable(msg string, args ...any) *HTTPError {
	return NewHTTPError(http.StatusServiceUnavailable, "service_unavailable", formatMsg(msg, args...))
}

func formatMsg(msg string, args ...any) string {
	if len(args) == 0 {
		return msg
	}
	return fmt.Sprintf(msg, args...)
}

func statusCodeKey(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case http.StatusConflict:
		return "conflict"
	case http.StatusUnprocessableEntity:
		return "validation_error"
	case http.StatusTooManyRequests:
		return "too_many_requests"
	case http.StatusServiceUnavailable:
		return "service_unavailable"
	default:
		return "internal_error"
	}
}

// FieldError describes a single DTO validation failure.
type FieldError struct {
	Field   string `json:"field"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

// ValidationErrors is a collection of field validation failures.
type ValidationErrors []FieldError

func (ve ValidationErrors) Error() string {
	if len(ve) == 0 {
		return "validation failed"
	}
	return fmt.Sprintf("validation failed: %s (%s)", ve[0].Field, ve[0].Message)
}

// AsHTTPError converts any error into a structured *HTTPError.
func AsHTTPError(err error) *HTTPError {
	if err == nil {
		return nil
	}
	var he *HTTPError
	if errors.As(err, &he) {
		return he
	}
	var ve ValidationErrors
	if errors.As(err, &ve) {
		return &HTTPError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "validation_error",
			Message: "request validation failed",
			Details: ve,
			Err:     err,
		}
	}
	return &HTTPError{
		Status:  http.StatusInternalServerError,
		Code:    "internal_error",
		Message: "internal server error",
		Err:     err,
	}
}

// ExceptionFilter handles errors returned from the request pipeline.
// Return true if the filter wrote a response and handled the error.
type ExceptionFilter interface {
	Catch(ctx *Ctx, err error) bool
}

// ExceptionFilterFunc adapts a function to ExceptionFilter.
type ExceptionFilterFunc func(ctx *Ctx, err error) bool

func (f ExceptionFilterFunc) Catch(ctx *Ctx, err error) bool { return f(ctx, err) }

// DefaultExceptionFilter serializes errors as structured JSON responses.
type DefaultExceptionFilter struct {
	// IncludeInternal exposes non-HTTPError messages (useful in development).
	IncludeInternal bool
}

func (f DefaultExceptionFilter) Catch(ctx *Ctx, err error) bool {
	if ctx.Written() {
		return true
	}
	he := AsHTTPError(err)
	resp := map[string]any{
		"status":  he.Status,
		"code":    he.Code,
		"message": he.Message,
	}
	if he.Details != nil {
		resp["details"] = he.Details
	}
	if f.IncludeInternal && he.Err != nil && he.Status >= 500 {
		resp["error"] = he.Err.Error()
	}
	if reqID := ctx.RequestID(); reqID != "" {
		resp["request_id"] = reqID
	}
	_ = ctx.JSON(he.Status, resp)
	return true
}
