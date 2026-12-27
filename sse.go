package forest

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// SSEEvent represents a full Server-Sent Event frame with optional ID and retry interval.
type SSEEvent struct {
	ID    string
	Event string
	Data  string
	Retry time.Duration
}

// SSEStream writes Server-Sent Events to an HTTP response.
type SSEStream struct {
	w       http.ResponseWriter
	flusher http.Flusher
}

// LastEventID returns the client's Last-Event-ID reconnect header (empty if not present).
func (c *Ctx) LastEventID() string {
	return strings.TrimSpace(c.Header("Last-Event-ID"))
}

// SSE upgrades the current response into a Server-Sent Events stream.
func (c *Ctx) SSE() (*SSEStream, error) {
	if c.res.buffered {
		return nil, streamingUnsupported()
	}
	flusher, ok := c.res.ResponseWriter.(http.Flusher)
	if !ok {
		return nil, InternalServerError("streaming unsupported by response writer")
	}
	h := c.res.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	c.res.WriteHeader(http.StatusOK)
	flusher.Flush()
	return &SSEStream{w: &c.res, flusher: flusher}, nil
}

// SendEvent writes a structured SSEEvent including optional id, event, retry (ms), and multiline data.
func (s *SSEStream) SendEvent(ev SSEEvent) error {
	var b strings.Builder
	if ev.ID != "" {
		b.WriteString("id: ")
		b.WriteString(strings.ReplaceAll(ev.ID, "\n", ""))
		b.WriteByte('\n')
	}
	if ev.Event != "" {
		b.WriteString("event: ")
		b.WriteString(strings.ReplaceAll(ev.Event, "\n", ""))
		b.WriteByte('\n')
	}
	if ev.Retry > 0 {
		b.WriteString("retry: ")
		b.WriteString(strconv.FormatInt(ev.Retry.Milliseconds(), 10))
		b.WriteByte('\n')
	}
	for _, line := range strings.Split(ev.Data, "\n") {
		b.WriteString("data: ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	if _, err := fmt.Fprint(s.w, b.String()); err != nil {
		return err
	}
	s.flusher.Flush()
	return nil
}

// Send writes a named SSE event with plain string data (handling multiline payloads).
func (s *SSEStream) Send(event, data string) error {
	return s.SendEvent(SSEEvent{Event: event, Data: data})
}

// SendJSON marshals v as JSON and sends it as an SSE event.
func (s *SSEStream) SendJSON(event string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.Send(event, string(data))
}

// Comment writes an SSE keepalive comment line.
func (s *SSEStream) Comment(text string) error {
	if _, err := fmt.Fprintf(s.w, ": %s\n\n", text); err != nil {
		return err
	}
	s.flusher.Flush()
	return nil
}

// StreamChannel forwards events from ch until ch closes or ctx is cancelled,
// optionally emitting periodic ": keepalive" comments to keep proxies/load balancers open.
func (s *SSEStream) StreamChannel(ctx context.Context, ch <-chan SSEEvent, keepAlive ...time.Duration) error {
	var ticker *time.Ticker
	var tickCh <-chan time.Time
	if len(keepAlive) > 0 && keepAlive[0] > 0 {
		ticker = time.NewTicker(keepAlive[0])
		defer ticker.Stop()
		tickCh = ticker.C
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tickCh:
			if err := s.Comment("keepalive"); err != nil {
				return err
			}
		case ev, ok := <-ch:
			if !ok {
				return nil
			}
			if err := s.SendEvent(ev); err != nil {
				return err
			}
		}
	}
}
