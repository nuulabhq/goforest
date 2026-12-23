package webhook

import (
	"context"
	"net/http"

	"github.com/nuulabhq/goforest/trace"
)

// startInboundSpan starts the span of one inbound webhook request. Behind the
// API's trace.Middleware it is an internal span under the request's http
// span; served on its own it is the http span, continuing the sender's trace
// when the request carries a W3C traceparent header.
func startInboundSpan(r *http.Request, path string) (context.Context, *trace.Span) {
	ctx := r.Context()
	if !trace.Enabled(ctx) {
		return ctx, nil
	}
	attrs := map[string]any{"webhook_path": path, trace.AttrHTTPMethod: r.Method}
	kind := trace.KindInternal
	var opts []trace.Option
	if trace.FromContext(ctx) == nil {
		kind = trace.KindHTTP
		attrs[trace.AttrHTTPPath] = r.URL.Path
		attrs[trace.AttrHTTPRoute] = "/webhooks" + path
		if tid, sid, ok := trace.ExtractHeader(r.Header); ok {
			opts = append(opts, trace.WithParent(tid, sid))
		}
	}
	opts = append(opts, trace.WithAttrs(attrs))
	return trace.Start(ctx, kind, "webhook "+path, opts...)
}

func endInboundSpan(span *trace.Span, status int, err error) {
	if span == nil {
		return
	}
	span.SetAttr(trace.AttrHTTPStatus, status)
	span.End(err)
}

// startSendSpan records an outgoing webhook.
func startSendSpan(ctx context.Context, req *http.Request, event string, bodyBytes int) (context.Context, *trace.Span) {
	if !trace.Enabled(ctx) {
		return ctx, nil
	}
	return trace.Start(ctx, trace.KindInternal, "webhook.send", trace.WithAttrs(map[string]any{
		"host": req.URL.Host, "event": event, "body_bytes": bodyBytes,
	}))
}
