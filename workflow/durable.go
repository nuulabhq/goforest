package workflow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/trace"
)

// FatalError marks a permanent step failure that must NOT be retried.
type FatalError struct {
	Err error
}

func (e *FatalError) Error() string {
	if e.Err == nil {
		return "fatal workflow error"
	}
	return e.Err.Error()
}

func (e *FatalError) Unwrap() error { return e.Err }

// NewFatalError wraps or creates a non-retryable FatalError.
func NewFatalError(msg string) error {
	return &FatalError{Err: errors.New(msg)}
}

// WrapFatal marks an existing error as non-retryable.
func WrapFatal(err error) error {
	if err == nil {
		return nil
	}
	return &FatalError{Err: err}
}

// IsFatal reports whether err is a FatalError.
func IsFatal(err error) bool {
	var fe *FatalError
	return errors.As(err, &fe)
}

// RetryableError requests an explicit retry delay (RetryAfter) for transient errors.
type RetryableError struct {
	Err        error
	RetryAfter time.Duration
}

func (e *RetryableError) Error() string {
	if e.Err == nil {
		return "retryable workflow error"
	}
	return e.Err.Error()
}

func (e *RetryableError) Unwrap() error { return e.Err }

// NewRetryableError creates a RetryableError with an explicit delay before the next attempt.
func NewRetryableError(msg string, retryAfter time.Duration) error {
	return &RetryableError{Err: errors.New(msg), RetryAfter: retryAfter}
}

// WrapRetryable marks an error as retryable after the given delay.
func WrapRetryable(err error, retryAfter time.Duration) error {
	if err == nil {
		return nil
	}
	return &RetryableError{Err: err, RetryAfter: retryAfter}
}

// IsRetryable reports whether err is a RetryableError and returns it if so.
func IsRetryable(err error) (*RetryableError, bool) {
	var re *RetryableError
	if errors.As(err, &re) {
		return re, true
	}
	return nil, false
}

// ============ Durable Hooks (defineHook / createHook / resumeHook) ============

var (
	// ErrHookNotFound is returned when a hook token is unknown or was already resumed.
	ErrHookNotFound = errors.New("workflow: hook token not found or already resumed")
	// ErrHookValidation is returned when a payload fails the hook's decoding or
	// DefineHook validator. The token stays open, so a corrected payload can
	// be sent again.
	ErrHookValidation = errors.New("workflow: hook validation failed")
)

type hookEntry struct {
	ch chan any
	// convert decodes/validates a raw payload into what Await expects. nil
	// means any payload is accepted as is.
	convert func(any) (any, error)
	owner   any
}

// HookManager coordinates token-based suspension and resumption of workflows.
type HookManager struct {
	mu      sync.Mutex
	waiters map[string]*hookEntry
}

// NewHookManager creates a HookManager.
func NewHookManager() *HookManager {
	return &HookManager{waiters: make(map[string]*hookEntry)}
}

func newRandomToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("tok-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// Create registers a new hook token (accepting any payload) and returns the
// token plus a channel for its payload.
func (hm *HookManager) Create(customToken ...string) (string, <-chan any) {
	return hm.create(nil, nil, customToken...)
}

func (hm *HookManager) create(convert func(any) (any, error), owner any, customToken ...string) (string, <-chan any) {
	tok := ""
	if len(customToken) > 0 && customToken[0] != "" {
		tok = customToken[0]
	} else {
		tok = newRandomToken()
	}
	ch := make(chan any, 1)
	hm.mu.Lock()
	hm.waiters[tok] = &hookEntry{ch: ch, convert: convert, owner: owner}
	hm.mu.Unlock()
	return tok, ch
}

// Exists reports whether token is waiting to be resumed.
func (hm *HookManager) Exists(token string) bool {
	hm.mu.Lock()
	defer hm.mu.Unlock()
	_, ok := hm.waiters[token]
	return ok
}

// Resume delivers a payload to a waiting hook token. If the token was created
// by a DefineHook definition (or as a webhook), the payload is decoded into
// the hook's type and validated first; a payload that fails returns an error
// wrapping ErrHookValidation and leaves the token open. A json.RawMessage
// payload is decoded as JSON. Unknown tokens return ErrHookNotFound.
func (hm *HookManager) Resume(token string, payload any) error {
	return hm.resume(token, payload, nil)
}

func (hm *HookManager) resume(token string, payload any, validatedBy any) error {
	hm.mu.Lock()
	entry, ok := hm.waiters[token]
	hm.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %q", ErrHookNotFound, token)
	}

	switch {
	case entry.convert != nil && (validatedBy == nil || validatedBy != entry.owner):
		converted, err := entry.convert(payload)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrHookValidation, err)
		}
		payload = converted
	case entry.convert == nil:
		if raw, isRaw := payload.(json.RawMessage); isRaw {
			var decoded any
			if len(raw) > 0 {
				if err := json.Unmarshal(raw, &decoded); err != nil {
					return fmt.Errorf("%w: invalid JSON: %w", ErrHookValidation, err)
				}
			}
			payload = decoded
		}
	}

	hm.mu.Lock()
	current, still := hm.waiters[token]
	if !still || current != entry {
		hm.mu.Unlock()
		return fmt.Errorf("%w: %q", ErrHookNotFound, token)
	}
	delete(hm.waiters, token)
	hm.mu.Unlock()

	entry.ch <- payload
	close(entry.ch)
	return nil
}

// Cancel removes an unused or timed-out hook token.
func (hm *HookManager) Cancel(token string) {
	hm.mu.Lock()
	delete(hm.waiters, token)
	hm.mu.Unlock()
}

// HookDef provides a type-safe reusable hook definition matching workflow-sdk.dev's defineHook().
type HookDef[T any] struct {
	Name     string
	Validate func(T) error
}

// DefineHook declares a typed hook definition. The validator runs on every
// resume path: HookDef.Resume, Engine.ResumeHook and Engine.ResumeHookJSON.
func DefineHook[T any](name string, validator ...func(T) error) *HookDef[T] {
	var fn func(T) error
	if len(validator) > 0 {
		fn = validator[0]
	}
	return &HookDef[T]{Name: name, Validate: fn}
}

// decode converts an untyped payload (T, json.RawMessage, or any
// JSON-encodable value) into T and runs the validator.
func (d *HookDef[T]) decode(raw any) (any, error) {
	var v T
	if typed, ok := raw.(T); ok {
		v = typed
	} else {
		data, isRaw := raw.(json.RawMessage)
		if !isRaw {
			var err error
			if data, err = json.Marshal(raw); err != nil {
				return nil, fmt.Errorf("encode payload: %w", err)
			}
		}
		if len(data) > 0 {
			if err := json.Unmarshal(data, &v); err != nil {
				return nil, fmt.Errorf("decode payload into %T: %w", v, err)
			}
		}
	}
	if d.Validate != nil {
		if err := d.Validate(v); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// HookHandle represents an active suspended hook instance.
type HookHandle[T any] struct {
	Token   string
	ch      <-chan any
	manager *HookManager
}

// Create allocates a new hook instance on the given engine. The token
// remembers this definition, so resuming it by token (for example over HTTP
// via Engine.ResumeHookJSON) decodes into T and runs the validator.
func (d *HookDef[T]) Create(engine *Engine, customToken ...string) *HookHandle[T] {
	tok, ch := engine.hooks.create(d.decode, d, customToken...)
	return &HookHandle[T]{Token: tok, ch: ch, manager: engine.hooks}
}

// Await blocks until the hook is resumed or ctx is cancelled, decoding payload into T.
func (h *HookHandle[T]) Await(ctx context.Context) (T, error) {
	var zero T
	span := trace.FromContext(ctx)
	span.AddEvent("hook.wait", map[string]any{"type": fmt.Sprintf("%T", zero)})
	select {
	case <-ctx.Done():
		h.manager.Cancel(h.Token)
		span.AddEvent("hook.cancelled", map[string]any{trace.AttrError: ctx.Err()})
		return zero, ctx.Err()
	case raw := <-h.ch:
		span.AddEvent("hook.resumed", nil)
		if typed, ok := raw.(T); ok {
			return typed, nil
		}
		data, err := json.Marshal(raw)
		if err != nil {
			return zero, fmt.Errorf("workflow: failed to encode hook payload: %w", err)
		}
		if err := json.Unmarshal(data, &zero); err != nil {
			return zero, fmt.Errorf("workflow: failed to decode hook payload: %w", err)
		}
		return zero, nil
	}
}

// Resume validates and delivers a typed payload to a waiting hook token.
func (d *HookDef[T]) Resume(engine *Engine, token string, payload T) error {
	if d.Validate != nil {
		if err := d.Validate(payload); err != nil {
			return fmt.Errorf("%w: %w", ErrHookValidation, err)
		}
	}
	return engine.hooks.resume(token, payload, d)
}

// ============ Durable Webhooks (createWebhook) ============

// WebhookRequest captures an inbound HTTP request that resumed a workflow webhook.
type WebhookRequest struct {
	Method  string              `json:"method"`
	Headers map[string][]string `json:"headers"`
	Query   url.Values          `json:"query"`
	Body    []byte              `json:"body"`
}

// JSON unmarshals the captured webhook body into target.
func (wr *WebhookRequest) JSON(target any) error {
	return json.Unmarshal(wr.Body, target)
}

// WebhookHandle represents a suspended durable HTTP webhook endpoint.
type WebhookHandle struct {
	Token   string
	URL     string
	ch      <-chan any
	manager *HookManager
}

func webhookPayload(raw any) (any, error) {
	if req, ok := raw.(*WebhookRequest); ok && req != nil {
		return req, nil
	}
	return nil, fmt.Errorf("webhook tokens are resumed by an HTTP request to their URL, got %T", raw)
}

// CreateWebhook allocates a cryptographic webhook token and endpoint at
// `/.well-known/workflow/v1/webhook/:token`.
func (e *Engine) CreateWebhook(baseURL ...string) *WebhookHandle {
	tok, ch := e.hooks.create(webhookPayload, webhookOwner)
	prefix := ""
	if len(baseURL) > 0 {
		prefix = baseURL[0]
	}
	return &WebhookHandle{
		Token:   tok,
		URL:     prefix + "/.well-known/workflow/v1/webhook/" + tok,
		ch:      ch,
		manager: e.hooks,
	}
}

var webhookOwner = new(int)

// Await blocks until an HTTP request arrives on this webhook URL or ctx is cancelled.
func (wh *WebhookHandle) Await(ctx context.Context) (*WebhookRequest, error) {
	span := trace.FromContext(ctx)
	span.AddEvent("webhook.wait", nil)
	select {
	case <-ctx.Done():
		wh.manager.Cancel(wh.Token)
		span.AddEvent("webhook.cancelled", map[string]any{trace.AttrError: ctx.Err()})
		return nil, ctx.Err()
	case raw := <-wh.ch:
		if req, ok := raw.(*WebhookRequest); ok && req != nil {
			span.AddEvent("webhook.received", map[string]any{"method": req.Method, "bytes": len(req.Body)})
		}
		req, ok := raw.(*WebhookRequest)
		if !ok {
			return nil, fmt.Errorf("workflow: unexpected webhook payload type %T", raw)
		}
		return req, nil
	}
}

// ResumeWebhook delivers an inbound HTTP request to a waiting webhook token.
func (e *Engine) ResumeWebhook(token string, req *WebhookRequest) error {
	return e.hooks.Resume(token, req)
}

// WebhookHTTPHandler returns an http.Handler serving `/.well-known/workflow/v1/webhook/:token`.
func (e *Engine) WebhookHTTPHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "/.well-known/workflow/v1/webhook/"
		token := strings.TrimPrefix(r.URL.Path, prefix)
		if token == "" {
			http.Error(w, "missing webhook token", http.StatusBadRequest)
			return
		}
		var body []byte
		if r.Body != nil {
			defer r.Body.Close()
			body, _ = io.ReadAll(r.Body)
		}

		req := &WebhookRequest{
			Method:  r.Method,
			Headers: r.Header.Clone(),
			Query:   r.URL.Query(),
			Body:    body,
		}
		err := e.ResumeWebhook(token, req)
		event(r.Context(), "webhook.resume", map[string]any{"ok": err == nil, "bytes": len(body)})
		if err != nil {
			status := http.StatusNotFound
			if errors.Is(err, ErrHookValidation) {
				status = http.StatusBadRequest
			}
			http.Error(w, err.Error(), status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
}

// ============ RunHandle (start / getRun) ============

// RunHandle mirrors workflow-sdk.dev's Run handle returned by start() / getRun().
type RunHandle struct {
	ID     string
	engine *Engine
	done   chan struct{}
}

// Status returns the current Status of the run.
func (rh *RunHandle) Status(ctx context.Context) (Status, error) {
	snap, err := rh.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	return snap.Status, nil
}

// Snapshot fetches the latest StateSnapshot from active memory, the finished
// runs of this engine, or persistence (in that order).
func (rh *RunHandle) Snapshot(ctx context.Context) (*StateSnapshot, error) {
	e := rh.engine
	e.mu.RLock()
	st, ok := e.running[rh.ID]
	if !ok {
		st, ok = e.finished[rh.ID]
	}
	e.mu.RUnlock()
	if ok && st != nil {
		snap := st.Snapshot()
		return &snap, nil
	}
	if len(e.persistences()) > 0 {
		st, err := e.loadPersisted(ctx, rh.ID)
		if err != nil {
			return nil, err
		}
		snap := st.Snapshot()
		return &snap, nil
	}
	return nil, fmt.Errorf("%w: %s", ErrRunNotFound, rh.ID)
}

// Done returns a channel closed when the workflow run completes (or nil if
// the run was not started or resumed by this engine).
func (rh *RunHandle) Done() <-chan struct{} {
	if rh == nil {
		return nil
	}
	return rh.done
}

// Wait blocks until the workflow run finishes and returns its final StateSnapshot.
func (rh *RunHandle) Wait(ctx context.Context) (*StateSnapshot, error) {
	if rh.done != nil {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-rh.done:
		}
	}
	return rh.Snapshot(ctx)
}

// StartRun starts a registered workflow in the background and returns a *RunHandle.
func (e *Engine) StartRun(ctx context.Context, workflowName string, input map[string]any) (*RunHandle, error) {
	wf, ok := e.lookupWorkflow(workflowName, "")
	if !ok {
		return nil, fmt.Errorf("workflow not found: %s", workflowName)
	}
	return e.launch(ctx, wf, newRunState(wf, input, e))
}

// GetRun returns a non-blocking RunHandle for an active, finished, or
// persisted workflow run. It does not check that the run exists; use
// RunExists or LookupRun for that.
func (e *Engine) GetRun(runID string) *RunHandle {
	e.mu.RLock()
	done := e.doneChans[runID]
	e.mu.RUnlock()
	return &RunHandle{ID: runID, engine: e, done: done}
}

// ResumeHook resumes a hook by token with an untyped payload (for example
// decoded from an HTTP body). Hooks created from a DefineHook definition
// decode the payload into their type and run its validator first.
// Errors wrap ErrHookNotFound or ErrHookValidation.
func (e *Engine) ResumeHook(token string, payload any) error {
	return e.hooks.Resume(token, payload)
}

// ResumeHookJSON resumes a hook by token with a raw JSON body. Typed hooks
// decode the body straight into their type (then validate); untyped hooks
// receive the body decoded into any. An empty body is a nil / zero payload.
// Errors wrap ErrHookNotFound or ErrHookValidation (invalid JSON included).
func (e *Engine) ResumeHookJSON(token string, body []byte) error {
	return e.hooks.Resume(token, json.RawMessage(body))
}

// HookExists reports whether a hook or webhook token is waiting to be resumed.
func (e *Engine) HookExists(token string) bool {
	return e.hooks.Exists(token)
}

// ============ Durable Step Streams (getWritable / Readable) ============

const (
	// DefaultStreamHistoryLimit is how many chunks are kept per run for
	// replay. Older chunks are dropped; a subscriber that falls further
	// behind than this skips the dropped chunks.
	DefaultStreamHistoryLimit = 1024
	// DefaultStreamRetainedRuns is how many finished runs keep their stream
	// history for late subscribers. Older finished runs are evicted.
	DefaultStreamRetainedRuns = 256
)

// SetStreamLimits overrides DefaultStreamHistoryLimit (chunks per run) and
// DefaultStreamRetainedRuns (finished runs whose history is kept). Values
// ≤ 0 keep the current setting.
func (e *Engine) SetStreamLimits(historyPerRun, retainedRuns int) {
	e.streams.mu.Lock()
	defer e.streams.mu.Unlock()
	if historyPerRun > 0 {
		e.streams.historyLimit = historyPerRun
	}
	if retainedRuns > 0 {
		e.streams.retainRuns = retainedRuns
	}
}

// StreamChunk represents a progress or output chunk emitted by a workflow step.
type StreamChunk struct {
	RunID     string    `json:"run_id"`
	StepName  string    `json:"step_name,omitempty"`
	Data      any       `json:"data"`
	Timestamp time.Time `json:"timestamp"`
}

// StreamWriter writes chunks from inside a workflow step to subscribers.
type StreamWriter struct {
	runID string
	hub   *streamHub
}

// Write emits a chunk to the run's output stream.
func (sw *StreamWriter) Write(stepName string, data any) {
	if sw == nil || sw.hub == nil {
		return
	}
	sw.hub.publish(sw.runID, StreamChunk{
		RunID:     sw.runID,
		StepName:  stepName,
		Data:      data,
		Timestamp: time.Now(),
	})
}

type runStream struct {
	chunks []StreamChunk
	base   int // absolute index of chunks[0]
	closed bool
	subs   map[*streamSub]struct{}
	notify chan struct{} // closed and replaced on every change
}

// streamSub is one Readable subscription. Chunks are pushed into out
// synchronously by publish while the subscriber keeps up (so a chunk written
// before the run ends is already buffered when Done() closes); a pump
// goroutine takes over with blocking sends when the buffer is full.
type streamSub struct {
	out  chan StreamChunk
	next int  // absolute index of the next chunk to deliver
	busy bool // the pump holds a chunk outside the hub lock
	done bool // out is closed
}

type streamHub struct {
	mu           sync.Mutex
	runs         map[string]*runStream
	closedOrder  []string
	historyLimit int
	retainRuns   int
}

func newStreamHub() *streamHub {
	return &streamHub{
		runs:         make(map[string]*runStream),
		historyLimit: DefaultStreamHistoryLimit,
		retainRuns:   DefaultStreamRetainedRuns,
	}
}

func (sh *streamHub) getLocked(runID string) *runStream {
	rs, ok := sh.runs[runID]
	if !ok {
		rs = &runStream{notify: make(chan struct{}), subs: make(map[*streamSub]struct{})}
		sh.runs[runID] = rs
	}
	return rs
}

func (rs *runStream) wake() {
	close(rs.notify)
	rs.notify = make(chan struct{})
}

func (rs *runStream) end() int { return rs.base + len(rs.chunks) }

func (rs *runStream) finishSub(sub *streamSub) {
	if !sub.done {
		sub.done = true
		close(sub.out)
	}
	delete(rs.subs, sub)
}

// open marks a run's stream as live (creating it, or reopening it on resume).
func (sh *streamHub) open(runID string) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	rs := sh.getLocked(runID)
	if rs.closed {
		rs.closed = false
		for i, id := range sh.closedOrder {
			if id == runID {
				sh.closedOrder = append(sh.closedOrder[:i:i], sh.closedOrder[i+1:]...)
				break
			}
		}
	}
}

func (sh *streamHub) publish(runID string, chunk StreamChunk) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	rs := sh.getLocked(runID)
	idx := rs.end()
	rs.chunks = append(rs.chunks, chunk)
	if over := len(rs.chunks) - sh.historyLimit; over > 0 {
		// Reslicing keeps memory bounded: once the backing array is full,
		// append reallocates and the dropped prefix is garbage collected.
		rs.chunks = rs.chunks[over:]
		rs.base += over
	}
	for sub := range rs.subs {
		if !sub.busy && sub.next == idx && len(sub.out) < cap(sub.out) {
			sub.out <- chunk // cannot block: room checked under the lock
			sub.next++
		}
	}
	rs.wake()
}

// close ends a run's stream: caught-up subscribers are closed now, lagging
// ones after their pump drains the history.
func (sh *streamHub) close(runID string) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	rs, ok := sh.runs[runID]
	if !ok || rs.closed {
		return
	}
	rs.closed = true
	for sub := range rs.subs {
		if !sub.busy && sub.next >= rs.end() {
			rs.finishSub(sub)
		}
	}
	rs.wake()
	sh.closedOrder = append(sh.closedOrder, runID)
	for len(sh.closedOrder) > sh.retainRuns {
		old := sh.closedOrder[0]
		sh.closedOrder = sh.closedOrder[1:]
		if r, ok := sh.runs[old]; ok && r.closed {
			delete(sh.runs, old)
		}
	}
}

// subscribe returns a channel pre-filled with the retained history that then
// follows new chunks until the run's stream closes or ctx ends.
func (sh *streamHub) subscribe(ctx context.Context, runID string) <-chan StreamChunk {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	rs, ok := sh.runs[runID]
	if !ok {
		out := make(chan StreamChunk)
		close(out)
		return out
	}

	sub := &streamSub{out: make(chan StreamChunk, len(rs.chunks)+32)}
	for _, c := range rs.chunks {
		sub.out <- c
	}
	sub.next = rs.end()
	if rs.closed {
		sub.done = true
		close(sub.out)
		return sub.out
	}
	rs.subs[sub] = struct{}{}
	go sh.pump(ctx, rs, sub)
	return sub.out
}

// pump delivers chunks the synchronous path could not (full buffer) and
// handles cancellation and closing.
func (sh *streamHub) pump(ctx context.Context, rs *runStream, sub *streamSub) {
	for {
		sh.mu.Lock()
		if sub.done {
			sh.mu.Unlock()
			return
		}
		if sub.next < rs.base {
			sub.next = rs.base // fell behind the retained history
		}
		if sub.next < rs.end() && len(sub.out) == cap(sub.out) {
			c := rs.chunks[sub.next-rs.base]
			sub.next++
			sub.busy = true
			sh.mu.Unlock()
			select {
			case sub.out <- c:
				sh.mu.Lock()
				sub.busy = false
				sh.mu.Unlock()
			case <-ctx.Done():
				sh.mu.Lock()
				sub.busy = false
				rs.finishSub(sub)
				sh.mu.Unlock()
				return
			}
			continue
		}
		if sub.next < rs.end() {
			// Room in the buffer: deliver without blocking.
			for sub.next < rs.end() && len(sub.out) < cap(sub.out) {
				sub.out <- rs.chunks[sub.next-rs.base]
				sub.next++
			}
			sh.mu.Unlock()
			continue
		}
		if rs.closed {
			rs.finishSub(sub)
			sh.mu.Unlock()
			return
		}
		wait := rs.notify
		sh.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			sh.mu.Lock()
			rs.finishSub(sub)
			sh.mu.Unlock()
			return
		}
	}
}

// GetWritable returns a StreamWriter for emitting chunks from within a step.
func GetWritable(state *State) *StreamWriter {
	if state == nil || state.engine == nil {
		return &StreamWriter{}
	}
	return &StreamWriter{runID: state.ID, hub: state.engine.streams}
}

// Readable returns a channel streaming the run's chunks: first the retained
// history (up to DefaultStreamHistoryLimit), then live chunks. The channel is
// closed when the run ends. For an unknown run (or one whose history was
// evicted) it is closed immediately. Use ReadableContext to stop reading
// early; with Readable, keep reading until the channel closes.
func (rh *RunHandle) Readable() <-chan StreamChunk {
	return rh.ReadableContext(context.Background())
}

// ReadableContext is Readable with cancellation: when ctx ends the
// subscription is removed and the channel is closed.
func (rh *RunHandle) ReadableContext(ctx context.Context) <-chan StreamChunk {
	if rh == nil || rh.engine == nil || rh.engine.streams == nil {
		ch := make(chan StreamChunk)
		close(ch)
		return ch
	}
	return rh.engine.streams.subscribe(ctx, rh.ID)
}
