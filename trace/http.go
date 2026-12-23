package trace

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

/* ───────────────────────── REST + SSE handler ───────────────────────── */

// streamHeartbeat is how often the SSE stream writes a keep-alive comment.
var streamHeartbeat = 15 * time.Second

// HandlerPrefix is the path the console expects the trace API under. Handler
// strips it when present, so it can be mounted with or without
// http.StripPrefix.
const HandlerPrefix = "/api/traces"

// Handler serves the trace API from store. Routes (relative to where it is
// mounted, normally HandlerPrefix):
//
//	GET /                              → {"traces": []Summary, "next": cursor}
//	    ?kind= &status= &q= &since= &until= (RFC3339 or a duration ago)
//	    &attr=key:value (repeatable) &min_duration= &max_duration= (Go durations)
//	    &before=<next cursor> &limit=
//	GET /spans                         → {"spans": []SpanData}, newest first, across traces
//	    ?kind= &status= &q= &since= &attr=key:value &limit=
//	GET /stream[?trace_id=&kind=]      → text/event-stream of SpanData ("event: span")
//	GET /{trace_id}                    → {"trace_id": ..., "spans": []SpanData}
//	    ?format=otlp                   → the trace as an OTLP/JSON ExportTraceServiceRequest
//	GET /{trace_id}/spans/{span_id}    → SpanData
//
// Mount it on a ServeMux with both patterns:
//
//	h := trace.Handler(store)
//	mux.Handle("/api/traces", h)
//	mux.Handle("/api/traces/", h)
func Handler(store *MemoryStore) http.Handler {
	return &apiHandler{store: store}
}

type apiHandler struct{ store *MemoryStore }

func (h *apiHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if h.store == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "tracing is not enabled")
		return
	}
	p := strings.TrimPrefix(r.URL.Path, HandlerPrefix)
	p = strings.Trim(p, "/")
	var parts []string
	if p != "" {
		parts = strings.Split(p, "/")
	}
	switch {
	case len(parts) == 0:
		h.list(w, r)
	case len(parts) == 1 && parts[0] == "stream":
		h.stream(w, r)
	case len(parts) == 1 && parts[0] == "spans":
		h.spans(w, r)
	case len(parts) == 1:
		spans, ok := h.store.Trace(parts[0])
		if !ok {
			writeJSONError(w, http.StatusNotFound, "trace not found")
			return
		}
		switch r.URL.Query().Get("format") {
		case "", "json":
			writeJSON(w, http.StatusOK, map[string]any{"trace_id": parts[0], "spans": spans})
		case "otlp":
			writeJSON(w, http.StatusOK, EncodeOTLP(spans, "forest", nil))
		default:
			writeJSONError(w, http.StatusBadRequest, "invalid format: want json or otlp")
		}
	case len(parts) == 3 && parts[1] == "spans":
		s, ok := h.store.Span(parts[0], parts[2])
		if !ok {
			writeJSONError(w, http.StatusNotFound, "span not found")
			return
		}
		writeJSON(w, http.StatusOK, s)
	default:
		writeJSONError(w, http.StatusNotFound, "not found")
	}
}

func (h *apiHandler) list(w http.ResponseWriter, r *http.Request) {
	q, err := ParseQuery(r.URL.Query())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, h.store.SearchPage(q))
}

func (h *apiHandler) spans(w http.ResponseWriter, r *http.Request) {
	q, err := ParseQuery(r.URL.Query())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	spans := h.store.SearchSpans(SpanQuery{Kind: q.Kind, Status: q.Status, Text: q.Text, Since: q.Since, Attr: q.Attr, Limit: q.Limit})
	writeJSON(w, http.StatusOK, map[string]any{"spans": spans})
}

// ParseQuery builds a Query from URL parameters (kind, status, q, since,
// until, attr=key:value, min_duration, max_duration, before, limit). since
// and until accept RFC3339 or a Go duration ("15m", meaning that long ago).
func ParseQuery(v map[string][]string) (Query, error) {
	get := func(k string) string {
		if vs := v[k]; len(vs) > 0 {
			return strings.TrimSpace(vs[0])
		}
		return ""
	}
	q := Query{Kind: Kind(get("kind")), Status: Status(get("status")), Text: get("q"), Before: get("before")}
	var err error
	if q.Since, err = parseTimeParam("since", get("since")); err != nil {
		return q, err
	}
	if q.Until, err = parseTimeParam("until", get("until")); err != nil {
		return q, err
	}
	if q.MinDuration, err = parseDurationParam("min_duration", get("min_duration")); err != nil {
		return q, err
	}
	if q.MaxDuration, err = parseDurationParam("max_duration", get("max_duration")); err != nil {
		return q, err
	}
	if s := get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			return q, fmt.Errorf("invalid limit %q", s)
		}
		q.Limit = min(n, 1000)
	}
	for _, a := range v["attr"] {
		k, val, ok := strings.Cut(a, ":")
		if !ok || k == "" {
			return q, fmt.Errorf("invalid attr %q: want key:value", a)
		}
		if q.Attr == nil {
			q.Attr = map[string]string{}
		}
		q.Attr[k] = val
	}
	return q, nil
}

// parseTimeParam reads an RFC3339 time or a positive duration ago.
func parseTimeParam(name, s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return time.Now().Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("invalid %s %q: want RFC3339 or a duration", name, s)
}

func parseDurationParam(name, s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid %s %q: want a duration such as 250ms", name, s)
	}
	return d, nil
}

func (h *apiHandler) stream(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	traceID := r.URL.Query().Get("trace_id")
	kind := Kind(r.URL.Query().Get("kind"))

	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("Cache-Control", "no-cache")
	hdr.Set("Connection", "keep-alive")
	hdr.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	sub, cancel := h.store.Subscribe(1024)
	defer cancel()

	if _, err := fmt.Fprint(w, "retry: 3000\n: connected\n\n"); err != nil {
		return
	}
	send := func(s SpanData) error {
		b, err := json.Marshal(s)
		if err != nil {
			return nil // skip unencodable span rather than drop the stream
		}
		_, err = fmt.Fprintf(w, "event: span\nid: %s\ndata: %s\n\n", s.SpanID, b)
		return err
	}
	// Replay what is already known about the requested trace, so a client
	// that opens the stream after the trace started sees it whole.
	if traceID != "" {
		if spans, ok := h.store.Trace(traceID); ok {
			for _, s := range spans {
				if send(s) != nil {
					return
				}
			}
		}
	}
	if rc.Flush() != nil {
		return
	}

	tick := time.NewTicker(streamHeartbeat)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil || rc.Flush() != nil {
				return
			}
		case s, ok := <-sub:
			if !ok {
				return
			}
			if (traceID != "" && s.TraceID != traceID) || (kind != "" && s.Kind != kind) {
				continue
			}
			if send(s) != nil || rc.Flush() != nil {
				return
			}
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

/* ───────────────────────── inbound request middleware ───────────────────────── */

// MiddlewareOptions configures NewMiddleware.
type MiddlewareOptions struct {
	// Skip reports requests that get no span. nil uses DefaultSkip.
	Skip func(r *http.Request) bool
	// RedactPath rewrites the path recorded in the span name and http.path,
	// to keep secrets in URLs out of traces. nil uses DefaultRedactPath.
	RedactPath func(path string) string
}

// webhookTokenPrefix is the route of durable workflow webhooks, whose last
// segment is a bearer token.
const webhookTokenPrefix = "/.well-known/workflow/v1/webhook/"

// DefaultRedactPath replaces the token of a workflow webhook URL
// (/.well-known/workflow/v1/webhook/<token>) with "{token}".
func DefaultRedactPath(p string) string {
	if i := strings.Index(p, webhookTokenPrefix); i >= 0 && len(p) > i+len(webhookTokenPrefix) {
		return p[:i+len(webhookTokenPrefix)] + "{token}"
	}
	return p
}

// ClientHeader marks requests from a client that asks not to be traced when
// it only reads (GET or HEAD), such as the console polling its screens. The
// value names the client ("console"). Writes are traced regardless.
const ClientHeader = "X-Forest-Client"

// DefaultSkip skips health probes, CORS preflights, websocket upgrades, reads
// of the trace API itself (a span per poll of the trace list would bury the
// runs it lists, and the stream would never end) and reads marked with
// ClientHeader.
func DefaultSkip(r *http.Request) bool {
	p := strings.TrimSuffix(r.URL.Path, "/")
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch {
	case r.Method == http.MethodOptions:
		return true
	case read && (strings.HasSuffix(p, HandlerPrefix) || strings.Contains(p, HandlerPrefix+"/")):
		return true
	case read && r.Header.Get(ClientHeader) != "":
		return true
	case p == "/health" || p == "/healthz" || p == "/readyz" || p == "/livez" ||
		strings.HasSuffix(p, "/health") || strings.HasSuffix(p, "/healthz"):
		return true
	case strings.HasSuffix(p, HandlerPrefix+"/stream"):
		return true
	case strings.EqualFold(r.Header.Get("Upgrade"), "websocket"):
		return true
	}
	return false
}

// Middleware records an http span for every inbound request (see
// NewMiddleware). Requests carrying a W3C traceparent header continue the
// caller's trace. The response gets an X-Trace-Id header.
func Middleware(next http.Handler) http.Handler {
	return NewMiddleware(MiddlewareOptions{})(next)
}

// NewMiddleware returns a configurable tracing middleware. Span attributes:
// http.method, http.route (the ServeMux pattern when one matched, else the
// path), http.path, http.status, http.bytes, plus remote_addr. Status ≥ 500
// marks the span as an error. When no recorder is installed the request is
// passed straight through.
func NewMiddleware(opts MiddlewareOptions) func(http.Handler) http.Handler {
	skip := opts.Skip
	if skip == nil {
		skip = DefaultSkip
	}
	redact := opts.RedactPath
	if redact == nil {
		redact = DefaultRedactPath
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if recorderFor(r.Context()) == nil || skip(r) {
				next.ServeHTTP(w, r)
				return
			}
			path := redact(r.URL.Path)
			spanOpts := []Option{WithAttrs(map[string]any{
				AttrHTTPMethod: r.Method,
				AttrHTTPPath:   path,
				"remote_addr":  r.RemoteAddr,
			})}
			if FromContext(r.Context()) == nil {
				if tid, sid, ok := ExtractHeader(r.Header); ok {
					spanOpts = append(spanOpts, WithParent(tid, sid))
				}
			}
			ctx, span := Start(r.Context(), KindHTTP, r.Method+" "+path, spanOpts...)
			w.Header().Set("X-Trace-Id", span.TraceID)
			sw := &statusWriter{ResponseWriter: w}
			r2 := r.WithContext(ctx)

			defer func() {
				route := r2.Pattern
				if route == "" {
					route = path
				} else if _, path, ok := strings.Cut(route, " "); ok {
					route = path // "GET /x/{id}" → "/x/{id}"
				}
				status := sw.status
				if status == 0 {
					status = http.StatusOK
				}
				span.mu.Lock()
				span.Name = r.Method + " " + route
				span.mu.Unlock()
				span.SetAttrs(map[string]any{AttrHTTPRoute: route, AttrHTTPStatus: status, AttrHTTPBytes: sw.bytes})
				if p := recover(); p != nil {
					span.SetAttr(AttrHTTPStatus, http.StatusInternalServerError)
					span.End(fmt.Errorf("panic: %v", p))
					panic(p)
				}
				if status >= 500 {
					span.EndStatus(StatusError, http.StatusText(status))
					return
				}
				span.End(nil)
			}()
			next.ServeHTTP(sw, r2)
		})
	}
}

// statusWriter captures the status code and body size. It forwards Flush and
// Hijack, and Unwrap lets http.ResponseController reach the original writer.
type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, errors.New("trace: response writer does not support hijacking")
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
