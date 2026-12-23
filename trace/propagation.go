package trace

import (
	"context"
	"net/http"
	"strings"
)

// Carrier keys written by Inject. "traceparent" follows the W3C Trace Context
// format; the forest-* keys carry the raw ids, so ids that are not W3C-shaped
// (custom trace ids) still round-trip.
const (
	TraceParentKey = "traceparent"
	TraceIDKey     = "forest-trace-id"
	SpanIDKey      = "forest-span-id"
)

// FormatTraceParent renders a W3C traceparent header value
// ("00-<32 hex trace id>-<16 hex span id>-01"). It returns "" when the ids
// are not valid W3C ids.
func FormatTraceParent(traceID, spanID string) string {
	if !isHexID(traceID, 32) || !isHexID(spanID, 16) {
		return ""
	}
	return "00-" + traceID + "-" + spanID + "-01"
}

// ParseTraceParent parses a W3C traceparent value. It accepts any version
// except "ff" and rejects all-zero ids, as W3C Trace Context requires.
func ParseTraceParent(v string) (traceID, spanID string, ok bool) {
	v = strings.TrimSpace(strings.ToLower(v))
	parts := strings.Split(v, "-")
	if len(parts) < 4 || len(parts[0]) != 2 || parts[0] == "ff" || !isHex(parts[0]) || len(parts[3]) != 2 || !isHex(parts[3]) {
		return "", "", false
	}
	if parts[0] == "00" && len(parts) != 4 {
		return "", "", false
	}
	traceID, spanID = parts[1], parts[2]
	if !isHexID(traceID, 32) || !isHexID(spanID, 16) {
		return "", "", false
	}
	return traceID, spanID, true
}

// TraceParent returns the W3C traceparent of the span in ctx, or "".
func TraceParent(ctx context.Context) string {
	s := FromContext(ctx)
	if s == nil {
		return ""
	}
	return FormatTraceParent(s.TraceID, s.SpanID)
}

// Inject writes the current span's ids into carrier (queue job metadata,
// outgoing webhook headers, ...). It does nothing when ctx has no span.
func Inject(ctx context.Context, carrier map[string]string) {
	s := FromContext(ctx)
	if s == nil || carrier == nil {
		return
	}
	InjectIDs(s.TraceID, s.SpanID, carrier)
}

// InjectIDs writes explicit ids into carrier.
func InjectIDs(traceID, spanID string, carrier map[string]string) {
	if carrier == nil || traceID == "" {
		return
	}
	if tp := FormatTraceParent(traceID, spanID); tp != "" {
		carrier[TraceParentKey] = tp
	}
	carrier[TraceIDKey] = traceID
	if spanID != "" {
		carrier[SpanIDKey] = spanID
	}
}

// Extract reads the parent ids Inject wrote (or a W3C traceparent set by
// another system). Keys are matched case-insensitively, so HTTP header maps
// work too.
func Extract(carrier map[string]string) (traceID, spanID string, ok bool) {
	if len(carrier) == 0 {
		return "", "", false
	}
	if t := lookupFold(carrier, TraceIDKey); t != "" {
		return t, lookupFold(carrier, SpanIDKey), true
	}
	if tp := lookupFold(carrier, TraceParentKey); tp != "" {
		return ParseTraceParent(tp)
	}
	return "", "", false
}

// ExtractOption returns a WithParent option for the ids in carrier, or a
// no-op option when it carries none. Use it to start a span that continues
// a trace recorded elsewhere:
//
//	ctx, span := trace.Start(ctx, trace.KindJob, job.Type, trace.ExtractOption(job.Metadata))
func ExtractOption(carrier map[string]string) Option {
	traceID, spanID, ok := Extract(carrier)
	if !ok {
		return func(*Span) {}
	}
	return WithParent(traceID, spanID)
}

// InjectHeader sets the traceparent (and forest id) headers on h from ctx.
func InjectHeader(ctx context.Context, h http.Header) {
	s := FromContext(ctx)
	if s == nil || h == nil {
		return
	}
	if tp := FormatTraceParent(s.TraceID, s.SpanID); tp != "" {
		h.Set(TraceParentKey, tp)
	}
	h.Set(TraceIDKey, s.TraceID)
	h.Set(SpanIDKey, s.SpanID)
}

// ExtractHeader reads parent ids from HTTP headers (traceparent or the forest
// id headers).
func ExtractHeader(h http.Header) (traceID, spanID string, ok bool) {
	if h == nil {
		return "", "", false
	}
	if t := h.Get(TraceIDKey); t != "" {
		return t, h.Get(SpanIDKey), true
	}
	if tp := h.Get(TraceParentKey); tp != "" {
		return ParseTraceParent(tp)
	}
	return "", "", false
}

func lookupFold(m map[string]string, key string) string {
	if v, ok := m[key]; ok {
		return v
	}
	for k, v := range m {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// isHexID reports whether s is n lowercase hex chars and not all zeros.
func isHexID(s string, n int) bool {
	return len(s) == n && isHex(s) && strings.Trim(s, "0") != ""
}
