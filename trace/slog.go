package trace

import (
	"context"
	"io"
	"log/slog"
	"os"
)

// SlogHandler wraps any slog.Handler to automatically correlate structured logs
// with the active trace.Span in ctx (injecting trace_id and span_id attributes)
// and recording WARN/ERROR log entries as events on the active span.
type SlogHandler struct {
	base slog.Handler
}

// WrapSlogHandler wraps base with automatic trace_id/span_id correlation.
func WrapSlogHandler(base slog.Handler) slog.Handler {
	if base == nil {
		base = slog.NewJSONHandler(os.Stdout, nil)
	}
	return &SlogHandler{base: base}
}

// NewLogger constructs a trace-correlated *slog.Logger (JSON or Text format).
func NewLogger(w io.Writer, jsonFormat bool, level slog.Level) *slog.Logger {
	if w == nil {
		w = os.Stdout
	}
	opts := &slog.HandlerOptions{Level: level}
	var base slog.Handler
	if jsonFormat {
		base = slog.NewJSONHandler(w, opts)
	} else {
		base = slog.NewTextHandler(w, opts)
	}
	return slog.New(WrapSlogHandler(base))
}

func (h *SlogHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.base.Enabled(ctx, level)
}

func (h *SlogHandler) Handle(ctx context.Context, r slog.Record) error {
	if sp := FromContext(ctx); sp != nil {
		cloned := r.Clone()
		if sp.TraceID != "" {
			cloned.AddAttrs(slog.String("trace_id", sp.TraceID))
		}
		if sp.SpanID != "" {
			cloned.AddAttrs(slog.String("span_id", sp.SpanID))
		}
		if r.Level >= slog.LevelWarn {
			attrs := map[string]any{"level": r.Level.String(), "message": r.Message}
			r.Attrs(func(a slog.Attr) bool {
				attrs[a.Key] = a.Value.Any()
				return true
			})
			sp.AddEvent("log."+r.Level.String(), attrs)
		}
		return h.base.Handle(ctx, cloned)
	}
	return h.base.Handle(ctx, r)
}

func (h *SlogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &SlogHandler{base: h.base.WithAttrs(attrs)}
}

func (h *SlogHandler) WithGroup(name string) slog.Handler {
	return &SlogHandler{base: h.base.WithGroup(name)}
}
