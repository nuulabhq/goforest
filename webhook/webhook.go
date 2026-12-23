// Package webhook provides webhook handling and queue integration.
package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/queue"
	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/workflow"
)

// WebhookHandler processes incoming webhooks and triggers jobs/workflows.
// It is safe for concurrent use: webhooks may be registered, enabled,
// disabled or removed while requests are being served.
type WebhookHandler struct {
	queue  queue.Queue
	engine *workflow.Engine
	mu     sync.RWMutex
	hooks  map[string]*WebhookConfig
	secret string
}

// WebhookConfig defines how a webhook triggers actions.
type WebhookConfig struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	Path       string        `json:"path"`
	Secret     string        `json:"secret,omitempty"`
	Action     WebhookAction `json:"action"`
	JobType    string        `json:"job_type,omitempty"`
	WorkflowID string        `json:"workflow_id,omitempty"`
	// Transform receives the raw request body exactly as received and
	// returns the job payload or workflow input (for workflows it must
	// return map[string]any).
	Transform func([]byte) any `json:"-"`
	Enabled   bool             `json:"enabled"`
	CreatedAt time.Time        `json:"created_at"`
}

// WebhookAction defines what the webhook triggers.
type WebhookAction string

const (
	ActionEnqueueJob    WebhookAction = "enqueue_job"
	ActionStartWorkflow WebhookAction = "start_workflow"
	ActionSignal        WebhookAction = "signal"
	ActionCustom        WebhookAction = "custom"
)

// WebhookPayload is the incoming webhook data.
//
// A body in the Forest envelope shape ({"event", "data", "timestamp",
// "source"} with an object "data" and no other keys) is decoded as is. Any
// other JSON object (GitHub, Stripe, ...) becomes Data unchanged; other JSON
// values arrive as {"body": <value>} and non-JSON bodies as {"raw": "<body>"}.
// For non-envelope bodies Event is taken from the X-Webhook-Event,
// X-GitHub-Event, X-Gitlab-Event or X-Event-Type header, or the body's
// "type" / "event" string field.
type WebhookPayload struct {
	Event     string         `json:"event"`
	Data      map[string]any `json:"data"`
	Timestamp time.Time      `json:"timestamp"`
	Source    string         `json:"source"`
	// Body is the raw request body (not serialized).
	Body []byte `json:"-"`
}

var envelopeKeys = map[string]bool{"event": true, "data": true, "timestamp": true, "source": true}

// ParsePayload decodes a webhook request body (see WebhookPayload). header
// may be nil.
func ParsePayload(body []byte, header http.Header) WebhookPayload {
	p := WebhookPayload{Body: body, Timestamp: time.Now()}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err == nil && fields != nil {
		if isEnvelope(fields) {
			var env WebhookPayload
			if err := json.Unmarshal(body, &env); err == nil {
				env.Body = body
				if env.Timestamp.IsZero() {
					env.Timestamp = p.Timestamp
				}
				if env.Data == nil {
					env.Data = map[string]any{}
				}
				return env
			}
		}
		var obj map[string]any
		_ = json.Unmarshal(body, &obj)
		p.Data = obj
	} else {
		var v any
		if err := json.Unmarshal(body, &v); err == nil {
			p.Data = map[string]any{"body": v}
		} else {
			p.Data = map[string]any{"raw": string(body)}
		}
	}

	for _, h := range []string{"X-Webhook-Event", "X-GitHub-Event", "X-Gitlab-Event", "X-Event-Type"} {
		if v := header.Get(h); v != "" {
			p.Event = v
			break
		}
	}
	if p.Event == "" {
		for _, k := range []string{"type", "event"} {
			if v, ok := p.Data[k].(string); ok && v != "" {
				p.Event = v
				break
			}
		}
	}
	return p
}

// isEnvelope reports whether a JSON object is a Forest envelope: it has an
// object "data" field and only envelope keys.
func isEnvelope(fields map[string]json.RawMessage) bool {
	data, ok := fields["data"]
	if !ok {
		return false
	}
	trimmed := strings.TrimSpace(string(data))
	if !strings.HasPrefix(trimmed, "{") {
		return false
	}
	for k := range fields {
		if !envelopeKeys[k] {
			return false
		}
	}
	return true
}

// NewWebhookHandler creates a new webhook handler.
func NewWebhookHandler(q queue.Queue, engine *workflow.Engine) *WebhookHandler {
	return &WebhookHandler{
		queue:  q,
		engine: engine,
		hooks:  make(map[string]*WebhookConfig),
	}
}

// Register adds a webhook configuration.
func (h *WebhookHandler) Register(cfg *WebhookConfig) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cfg.CreatedAt = time.Now()
	cfg.Enabled = true
	h.hooks[cfg.Path] = cfg
}

// RegisterJobWebhook creates a webhook that enqueues a job.
func (h *WebhookHandler) RegisterJobWebhook(path, jobType string) {
	h.Register(&WebhookConfig{
		ID:      fmt.Sprintf("wh-%d", time.Now().UnixNano()),
		Name:    jobType + " webhook",
		Path:    path,
		Action:  ActionEnqueueJob,
		JobType: jobType,
	})
}

// RegisterWorkflowWebhook creates a webhook that starts a workflow.
func (h *WebhookHandler) RegisterWorkflowWebhook(path, workflowID string) {
	h.Register(&WebhookConfig{
		ID:         fmt.Sprintf("wh-%d", time.Now().UnixNano()),
		Name:       workflowID + " webhook",
		Path:       path,
		Action:     ActionStartWorkflow,
		WorkflowID: workflowID,
	})
}

// SetGlobalSecret sets a default secret for HMAC validation.
func (h *WebhookHandler) SetGlobalSecret(secret string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.secret = secret
}

// Handler returns an HTTP handler for webhooks.
//
// Every request gets a span (see startInboundSpan): an http span that honors
// the sender's W3C traceparent when the request is not already traced, or an
// internal "webhook" span under the API's http span. The job it enqueues or
// the workflow it starts is a child of that span.
func (h *WebhookHandler) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}

		// Find matching webhook
		path := strings.TrimPrefix(r.URL.Path, "/webhooks")
		ctx, span := startInboundSpan(r, path)
		r = r.WithContext(ctx)
		status := http.StatusOK
		var outcome error
		defer func() { endInboundSpan(span, status, outcome) }()
		httpError := func(msg string, code int) {
			status = code
			outcome = errors.New(msg)
			http.Error(w, msg, code)
		}
		h.mu.RLock()
		hook, ok := h.hooks[path]
		var cfg WebhookConfig
		if ok {
			cfg = *hook
		}
		globalSecret := h.secret
		h.mu.RUnlock()
		if !ok {
			httpError("Webhook not found", http.StatusNotFound)
			return
		}
		span.SetAttrs(map[string]any{"webhook_id": cfg.ID, "webhook": cfg.Name, "action": string(cfg.Action)})

		if !cfg.Enabled {
			httpError("Webhook disabled", http.StatusServiceUnavailable)
			return
		}

		// Read body
		body, err := io.ReadAll(r.Body)
		if err != nil {
			httpError("Failed to read body", http.StatusBadRequest)
			return
		}

		// Validate signature if secret is set
		secret := cfg.Secret
		if secret == "" {
			secret = globalSecret
		}
		if secret != "" {
			sig := r.Header.Get("X-Webhook-Signature")
			if !h.validateSignature(body, sig, secret) {
				span.SetAttr("signature_valid", false)
				httpError("Invalid signature", http.StatusUnauthorized)
				return
			}
			span.SetAttr("signature_valid", true)
		}

		// Parse payload
		payload := ParsePayload(body, r.Header)
		span.SetAttrs(map[string]any{"event": payload.Event, "body_bytes": len(body)})
		span.SetInput(body)

		// Execute action (ctx carries the webhook span)
		result, err := h.executeAction(ctx, &cfg, payload)
		if err != nil {
			httpError(err.Error(), http.StatusInternalServerError)
			return
		}
		if m, ok := result.(map[string]string); ok {
			for k, v := range m {
				span.SetAttr(k, v)
			}
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"success": true,
			"result":  result,
		})
	})
}

func (h *WebhookHandler) executeAction(ctx context.Context, cfg *WebhookConfig, payload WebhookPayload) (any, error) {
	switch cfg.Action {
	case ActionEnqueueJob:
		// Transform payload if transformer is set
		if h.queue == nil {
			return nil, fmt.Errorf("no queue configured")
		}
		var jobPayload any = payload.Data
		if cfg.Transform != nil {
			jobPayload = cfg.Transform(payload.Body)
		}

		job, err := queue.NewJob(cfg.JobType, jobPayload)
		if err != nil {
			return nil, err
		}
		job.WithMetadata("webhook_id", cfg.ID)
		job.WithMetadata("webhook_event", payload.Event)

		if err := h.queue.Enqueue(ctx, job); err != nil {
			return nil, err
		}
		return map[string]string{"job_id": job.ID}, nil

	case ActionStartWorkflow:
		if h.engine == nil {
			return nil, fmt.Errorf("no workflow engine configured")
		}
		input := payload.Data
		if cfg.Transform != nil {
			out := cfg.Transform(payload.Body)
			m, ok := out.(map[string]any)
			if !ok && out != nil {
				return nil, fmt.Errorf("transform for workflow webhook must return map[string]any, got %T", out)
			}
			input = m
		}

		stateID, err := h.engine.Start(ctx, cfg.WorkflowID, input)
		if err != nil {
			return nil, err
		}
		return map[string]string{"workflow_state_id": stateID}, nil

	case ActionSignal:
		// Signal an existing workflow (requires engine.Signal method)
		// workflowID := payload.Data["workflow_id"].(string)
		// signal := payload.Data["signal"].(string)
		// return nil, h.engine.Signal(workflowID, signal, payload.Data)
		return nil, fmt.Errorf("signal action not yet implemented")

	default:
		return nil, fmt.Errorf("unknown action: %s", cfg.Action)
	}
}

func (h *WebhookHandler) validateSignature(body []byte, signature, secret string) bool {
	if signature == "" {
		return false
	}

	// Remove "sha256=" prefix if present
	signature = strings.TrimPrefix(signature, "sha256=")

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))

	return hmac.Equal([]byte(signature), []byte(expected))
}

// List returns all registered webhooks.
func (h *WebhookHandler) List() []*WebhookConfig {
	h.mu.RLock()
	defer h.mu.RUnlock()
	result := make([]*WebhookConfig, 0, len(h.hooks))
	for _, cfg := range h.hooks {
		copy := *cfg
		result = append(result, &copy)
	}
	return result
}

// Enable enables a webhook by path.
func (h *WebhookHandler) Enable(path string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if cfg, ok := h.hooks[path]; ok {
		cfg.Enabled = true
	}
}

// Disable disables a webhook by path.
func (h *WebhookHandler) Disable(path string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if cfg, ok := h.hooks[path]; ok {
		cfg.Enabled = false
	}
}

// Remove removes a webhook by path.
func (h *WebhookHandler) Remove(path string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.hooks, path)
}

// ============ Webhook Tool for Agents ============

// WebhookTool creates a tool for agents to register/trigger webhooks.
type WebhookTool struct {
	handler *WebhookHandler
}

// NewWebhookTool creates a webhook tool.
func NewWebhookTool(handler *WebhookHandler) *WebhookTool {
	return &WebhookTool{handler: handler}
}

// SendWebhookInput is the input for sending a webhook.
type SendWebhookInput struct {
	URL     string            `json:"url" description:"Target URL to send webhook to"`
	Event   string            `json:"event" description:"Event type/name"`
	Data    map[string]any    `json:"data" description:"Webhook payload data"`
	Headers map[string]string `json:"headers" description:"Optional HTTP headers"`
}

// SendWebhook sends an outgoing webhook.
func (wt *WebhookTool) SendWebhook(ctx context.Context, input SendWebhookInput) (string, error) {
	payload := WebhookPayload{
		Event:     input.Event,
		Data:      input.Data,
		Timestamp: time.Now(),
		Source:    "forest",
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, "POST", input.URL, strings.NewReader(string(body)))
	if err != nil {
		return "", err
	}

	req.Header.Set("Content-Type", "application/json")
	for k, v := range input.Headers {
		req.Header.Set(k, v)
	}
	ctx, span := startSendSpan(ctx, req, input.Event, len(body))
	trace.InjectHeader(ctx, req.Header) // a Forest receiver continues this trace

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		span.End(err)
		return "", err
	}
	span.SetAttr(trace.AttrHTTPStatus, resp.StatusCode)
	if resp.StatusCode >= 400 {
		span.EndStatus(trace.StatusError, resp.Status)
	} else {
		span.End(nil)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(resp.Body)

	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("webhook failed with status %d: %s", resp.StatusCode, string(respBody))
	}

	return fmt.Sprintf("Webhook sent successfully. Status: %d, Response: %s", resp.StatusCode, string(respBody)), nil
}
