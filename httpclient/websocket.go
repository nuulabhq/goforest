package httpclient

import (
	"context"
	"net/http"
	"strings"

	"github.com/coder/websocket"
	"github.com/nuulabhq/goforest/trace"
)

// WebSocketOptions configures an outbound WebSocket dial backed by
// github.com/coder/websocket.
type WebSocketOptions struct {
	// Subprotocols lists Sec-WebSocket-Protocol values to offer during the handshake.
	Subprotocols []string
	// Headers specifies additional handshake HTTP headers (merged over Client defaults and CallOptions).
	Headers http.Header
	// Host optionally overrides the Host header sent on the upgrade request.
	Host string
	// ReadLimit optionally sets the maximum message size on the returned *websocket.Conn.
	// Values <= 0 keep github.com/coder/websocket's default read limit.
	ReadLimit int64
	// CompressionMode controls RFC 7692 permessage-deflate negotiation.
	CompressionMode websocket.CompressionMode
	// CompressionThreshold sets the minimum message byte size before compression applies.
	CompressionThreshold int
	// OnPingReceived optionally handles incoming ping control frames.
	OnPingReceived func(ctx context.Context, payload []byte) bool
	// OnPongReceived optionally handles incoming pong control frames.
	OnPongReceived func(ctx context.Context, payload []byte)
}

// DialWebSocket opens an outbound WebSocket connection using github.com/coder/websocket.
//
// Relative paths are resolved against Config.BaseURL, converting http/https schemes to
// ws/wss. DefaultHeaders, CallOptions (headers, bearer auth, query parameters, WithTimeout),
// RequestInterceptors, W3C traceparent propagation, and the Client's HTTP transport and
// handshake timeout are applied automatically. Config.Timeout bounds only the handshake
// (not the lifetime of the established WebSocket connection).
//
// The caller owns the returned *websocket.Conn and MUST close it (e.g., via CloseNow or
// Close) when finished. Per github.com/coder/websocket, resp.Body does not need to be closed.
func (c *Client) DialWebSocket(ctx context.Context, path string, wsOpts *WebSocketOptions, opts ...CallOption) (*websocket.Conn, *http.Response, error) {
	opt := collectCallOptions(opts)

	dialCtx := ctx
	var cancel context.CancelFunc
	httpClient := c.httpClient
	if opt.timeout > 0 {
		dialCtx, cancel = context.WithTimeout(ctx, opt.timeout)
		defer cancel()
		httpClient = c.streamingHTTPClient()
	}

	fullURL := toWebSocketURL(c.resolveURL(path, opt.query))

	dialCtx, sp := trace.Start(dialCtx, trace.KindHTTP, "ws.client "+path,
		trace.WithAttrs(map[string]any{
			"http.method": http.MethodGet,
			"http.url":    fullURL,
		}),
	)

	req, err := c.prepareRequest(dialCtx, http.MethodGet, fullURL, nil, "", opt)
	if err != nil {
		sp.End(err)
		return nil, nil, err
	}

	hdrs := req.Header.Clone()
	if wsOpts != nil {
		for k, vals := range wsOpts.Headers {
			hdrs[k] = append([]string(nil), vals...)
		}
	}

	dialOpts := &websocket.DialOptions{
		HTTPClient: httpClient,
		HTTPHeader: hdrs,
		Host:       req.Host,
	}
	if wsOpts != nil {
		dialOpts.Subprotocols = append([]string(nil), wsOpts.Subprotocols...)
		if wsOpts.Host != "" {
			dialOpts.Host = wsOpts.Host
		}
		dialOpts.CompressionMode = wsOpts.CompressionMode
		dialOpts.CompressionThreshold = wsOpts.CompressionThreshold
		dialOpts.OnPingReceived = wsOpts.OnPingReceived
		dialOpts.OnPongReceived = wsOpts.OnPongReceived
	}

	conn, resp, err := websocket.Dial(req.Context(), req.URL.String(), dialOpts)
	if resp != nil {
		sp.SetAttr("http.status_code", resp.StatusCode)
	}
	if err != nil {
		sp.End(err)
		return nil, resp, err
	}
	if wsOpts != nil && wsOpts.ReadLimit > 0 {
		conn.SetReadLimit(wsOpts.ReadLimit)
	}
	if sub := conn.Subprotocol(); sub != "" {
		sp.SetAttr("ws.subprotocol", sub)
	}
	sp.End(nil)
	return conn, resp, nil
}

func toWebSocketURL(raw string) string {
	switch {
	case strings.HasPrefix(raw, "http://"):
		return "ws://" + strings.TrimPrefix(raw, "http://")
	case strings.HasPrefix(raw, "https://"):
		return "wss://" + strings.TrimPrefix(raw, "https://")
	default:
		return raw
	}
}
