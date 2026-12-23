package workflowkit

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/workflow"
)

// Remote actions are served by the customer's own app (Node, Python, Go,
// anything that speaks HTTP). Forest calls one endpoint with signed POST
// requests:
//
//	{"type": "catalog"}                        → {"actions": [Action, ...]}
//	{"type": "invoke", "kind": ..., "input": ..., "event": ..., "steps": ..., "run": ...}
//	                                           → {"output": ...}  or  {"error": "...", "retryable": bool}
//
// Every request carries:
//
//	X-Forest-Timestamp: <unix seconds>
//	X-Forest-Delivery:  <random id, unique per request>
//	X-Forest-Signature: v1=<hex HMAC-SHA256(secret, timestamp + "." + delivery + "." + body)>
//
// Receivers must check the signature in constant time, reject timestamps
// outside the replay window (default 5 minutes) and should reject repeated
// delivery ids within it. createActionHandler in @nuulab/workflow-kit/server
// and RemoteHandler here do all three.
const (
	HeaderTimestamp = "X-Forest-Timestamp"
	HeaderDelivery  = "X-Forest-Delivery"
	HeaderSignature = "X-Forest-Signature"
	// DefaultReplayWindow is how far a request's timestamp may be from the
	// receiver's clock.
	DefaultReplayWindow = 5 * time.Minute
)

// RemoteEndpoint is a customer endpoint serving actions.
type RemoteEndpoint struct {
	ID     string `json:"id"`
	URL    string `json:"url"`
	Secret string `json:"secret,omitempty"` // never returned by the API
	// Actions are the kinds the endpoint served at the last sync.
	Actions  []string  `json:"actions,omitempty"`
	LastSync time.Time `json:"last_sync,omitzero"`
	Error    string    `json:"error,omitempty"`
	Created  time.Time `json:"created_at,omitzero"`
}

// public returns the endpoint without its secret.
func (r RemoteEndpoint) public() RemoteEndpoint {
	r.Secret = ""
	return r
}

// SignRequest computes the X-Forest-Signature value.
func SignRequest(secret string, timestamp int64, delivery string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(m, "%d.%s.", timestamp, delivery)
	m.Write(body)
	return "v1=" + hex.EncodeToString(m.Sum(nil))
}

// ErrSignature is returned by VerifyRequest for a bad, stale or replayed request.
var ErrSignature = errors.New("workflowkit: invalid request signature")

// ReplayGuard remembers delivery ids for the replay window.
type ReplayGuard struct {
	mu     sync.Mutex
	seen   map[string]time.Time
	window time.Duration
}

// NewReplayGuard returns a guard for window (DefaultReplayWindow if ≤ 0).
func NewReplayGuard(window time.Duration) *ReplayGuard {
	if window <= 0 {
		window = DefaultReplayWindow
	}
	return &ReplayGuard{seen: map[string]time.Time{}, window: window}
}

// check records id and reports whether it is new.
func (g *ReplayGuard) check(id string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.seen) > 4096 {
		for k, t := range g.seen {
			if now.Sub(t) > 2*g.window {
				delete(g.seen, k)
			}
		}
	}
	if _, dup := g.seen[id]; dup {
		return false
	}
	g.seen[id] = now
	return true
}

// VerifyRequest checks the signature headers of a request body. guard may be
// nil (no replay protection beyond the timestamp window).
func VerifyRequest(secret string, h http.Header, body []byte, guard *ReplayGuard, now time.Time) error {
	window := DefaultReplayWindow
	if guard != nil {
		window = guard.window
	}
	ts, err := strconv.ParseInt(h.Get(HeaderTimestamp), 10, 64)
	if err != nil {
		return fmt.Errorf("%w: missing timestamp", ErrSignature)
	}
	if d := now.Sub(time.Unix(ts, 0)); d > window || d < -window {
		return fmt.Errorf("%w: timestamp outside the replay window", ErrSignature)
	}
	delivery := h.Get(HeaderDelivery)
	if delivery == "" || len(delivery) > 128 {
		return fmt.Errorf("%w: missing delivery id", ErrSignature)
	}
	want := SignRequest(secret, ts, delivery, body)
	if !hmac.Equal([]byte(h.Get(HeaderSignature)), []byte(want)) {
		return fmt.Errorf("%w: signature mismatch", ErrSignature)
	}
	if guard != nil && !guard.check(delivery, now) {
		return fmt.Errorf("%w: replayed delivery", ErrSignature)
	}
	return nil
}

func randomID(prefix string, n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

// remoteClient calls remote endpoints.
type remoteClient struct {
	http *http.Client
	now  func() time.Time
}

// post sends a signed request and decodes the JSON response into out. It
// returns the HTTP status (0 on transport errors).
func (c *remoteClient) post(ctx context.Context, ep *RemoteEndpoint, payload any, out any) (int, http.Header, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep.URL, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	ts := c.now().Unix()
	delivery := randomID("dlv_", 12)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "forest-workflow-kit/1")
	req.Header.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(HeaderDelivery, delivery)
	req.Header.Set(HeaderSignature, SignRequest(ep.Secret, ts, delivery, body))
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return resp.StatusCode, resp.Header, err
	}
	if len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil && resp.StatusCode < 300 {
			return resp.StatusCode, resp.Header, fmt.Errorf("remote returned invalid JSON: %v", err)
		}
	}
	return resp.StatusCode, resp.Header, nil
}

// catalog fetches the actions an endpoint serves.
func (c *remoteClient) catalog(ctx context.Context, ep *RemoteEndpoint) ([]Action, error) {
	var res struct {
		Actions []Action `json:"actions"`
		Error   string   `json:"error"`
	}
	status, _, err := c.post(ctx, ep, map[string]any{"type": "catalog"}, &res)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		msg := res.Error
		if msg == "" {
			msg = http.StatusText(status)
		}
		return nil, fmt.Errorf("catalog request failed: %d %s", status, msg)
	}
	return res.Actions, nil
}

// invoke runs one remote action. 4xx answers (except 408 and 429) are
// permanent failures; other failures are retried by the node's policy.
func (c *remoteClient) invoke(ctx context.Context, ep *RemoteEndpoint, call *Call) (any, error) {
	var res struct {
		Output    any    `json:"output"`
		Error     string `json:"error"`
		Retryable *bool  `json:"retryable"`
	}
	payload := struct {
		Type string `json:"type"`
		*Call
	}{"invoke", call}
	status, h, err := c.post(ctx, ep, payload, &res)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("remote action %s: %w", call.Kind, err)
	}
	if status >= 200 && status < 300 && res.Error == "" {
		return res.Output, nil
	}
	msg := res.Error
	if msg == "" {
		msg = fmt.Sprintf("HTTP %d", status)
	}
	e := fmt.Errorf("%s", msg)
	switch {
	case res.Retryable != nil && !*res.Retryable:
		return nil, workflow.WrapFatal(e)
	case status >= 400 && status < 500 && status != 408 && status != 429 && res.Retryable == nil:
		return nil, workflow.WrapFatal(e)
	}
	if ra := h.Get("Retry-After"); ra != "" {
		if secs, err := strconv.Atoi(ra); err == nil && secs > 0 && secs <= 3600 {
			return nil, workflow.WrapRetryable(e, time.Duration(secs)*time.Second)
		}
	}
	return nil, e
}

func validateRemoteURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%w: url must be an absolute http(s) URL", ErrValidation)
	}
	return nil
}

// RemoteHandler serves actions to a Forest kit over the remote protocol, for
// Go apps that run their actions in another process. It verifies signatures,
// the replay window and delivery ids.
func RemoteHandler(secret string, actions ...Action) http.Handler {
	byKind := map[string]Action{}
	for _, a := range actions {
		byKind[a.Kind] = a
	}
	guard := NewReplayGuard(DefaultReplayWindow)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			_, _ = w.Write([]byte(`{"error":"method not allowed"}`))
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
		if err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		if err := VerifyRequest(secret, r.Header, body, guard, time.Now()); err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		var req struct {
			Type string `json:"type"`
			Call
		}
		if err := json.Unmarshal(body, &req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch req.Type {
		case "catalog":
			list := make([]Action, 0, len(byKind))
			for _, a := range byKind {
				list = append(list, a)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"actions": list})
		case "invoke":
			a, ok := byKind[req.Kind]
			if !ok || a.Handler == nil {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "unknown action " + req.Kind, "retryable": false})
				return
			}
			out, err := a.Handler(r.Context(), &req.Call)
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error(), "retryable": !workflow.IsFatal(err)})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"output": out})
		default:
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "unknown request type " + strings.TrimSpace(req.Type)})
		}
	})
}
