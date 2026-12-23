// Package cassette provides deterministic record-and-replay testing for LLM
// HTTP traffic and core.ToolLLM calls (inspired by rig-cassette / VCR).
//
// In ModeRecord, requests pass through to the real model/transport and each
// interaction is saved to a JSON cassette file with secret headers scrubbed.
// In ModeReplay, interactions are replayed offline with zero network calls.
// In ModeAuto, the cassette replays when the file exists and records otherwise.
package cassette

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nuulabhq/goforest/core"
)

// Mode controls whether a cassette records, replays, or auto-detects from disk.
type Mode string

const (
	ModeAuto   Mode = "auto"
	ModeRecord Mode = "record"
	ModeReplay Mode = "replay"
)

var secretHeaderNames = map[string]bool{
	"authorization":       true,
	"x-api-key":           true,
	"api-key":             true,
	"x-goog-api-key":      true,
	"cookie":              true,
	"set-cookie":          true,
	"proxy-authorization": true,
}

// HTTPInteraction stores one recorded HTTP request/response pair.
type HTTPInteraction struct {
	Method          string              `json:"method"`
	URL             string              `json:"url"`
	RequestHeaders  map[string][]string `json:"request_headers,omitempty"`
	RequestBody     string              `json:"request_body,omitempty"`
	StatusCode      int                 `json:"status_code"`
	ResponseHeaders map[string][]string `json:"response_headers,omitempty"`
	ResponseBody    string              `json:"response_body,omitempty"`
}

// Transport is an http.RoundTripper that records or replays HTTP traffic to a JSON file.
type Transport struct {
	Path      string
	Mode      Mode
	Base      http.RoundTripper
	recording bool

	mu      sync.Mutex
	entries []HTTPInteraction
	cursor  int
}

// NewTransport opens or creates an HTTP cassette at path. Call Save() when finished recording.
func NewTransport(path string, mode Mode, base http.RoundTripper) (*Transport, error) {
	if path == "" {
		return nil, errors.New("cassette: file path is required")
	}
	if mode == "" {
		mode = ModeAuto
	}
	if base == nil {
		base = http.DefaultTransport
	}
	t := &Transport{Path: path, Mode: mode, Base: base}

	_, statErr := os.Stat(path)
	exists := statErr == nil
	switch mode {
	case ModeRecord:
		t.recording = true
	case ModeReplay:
		if !exists {
			return nil, fmt.Errorf("cassette: replay file %s does not exist", path)
		}
		if err := t.load(); err != nil {
			return nil, err
		}
	case ModeAuto:
		if exists {
			if err := t.load(); err != nil {
				return nil, err
			}
		} else {
			t.recording = true
		}
	default:
		return nil, fmt.Errorf("cassette: unknown mode %q", mode)
	}
	return t, nil
}

func (t *Transport) load() error {
	raw, err := os.ReadFile(t.Path)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, &t.entries)
}

// Save writes recorded HTTP interactions to disk (no-op in replay mode).
func (t *Transport) Save() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.recording {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(t.Path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(t.entries, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(t.Path, append(raw, '\n'), 0o644)
}

// RoundTrip implements http.RoundTripper.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	var reqBody []byte
	if req.Body != nil {
		var err error
		reqBody, err = io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(reqBody))
	}

	if !t.recording {
		t.mu.Lock()
		if t.cursor >= len(t.entries) {
			t.mu.Unlock()
			return nil, fmt.Errorf("cassette: exhausted (%d interactions) on %s %s", len(t.entries), req.Method, req.URL.String())
		}
		entry := t.entries[t.cursor]
		t.cursor++
		t.mu.Unlock()

		hdr := http.Header{}
		for k, vs := range entry.ResponseHeaders {
			hdr[k] = append([]string(nil), vs...)
		}
		return &http.Response{
			StatusCode: entry.StatusCode,
			Status:     fmt.Sprintf("%d %s", entry.StatusCode, http.StatusText(entry.StatusCode)),
			Header:     hdr,
			Body:       io.NopCloser(strings.NewReader(entry.ResponseBody)),
			Request:    req,
		}, nil
	}

	resp, err := t.Base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	respBody, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(respBody))

	t.mu.Lock()
	t.entries = append(t.entries, HTTPInteraction{
		Method:          req.Method,
		URL:             req.URL.String(),
		RequestHeaders:  scrubHeaders(req.Header),
		RequestBody:     string(reqBody),
		StatusCode:      resp.StatusCode,
		ResponseHeaders: scrubHeaders(resp.Header),
		ResponseBody:    string(respBody),
	})
	t.mu.Unlock()
	return resp, nil
}

func scrubHeaders(h http.Header) map[string][]string {
	out := make(map[string][]string, len(h))
	for k, vs := range h {
		if secretHeaderNames[strings.ToLower(k)] {
			out[k] = []string{"[REDACTED]"}
		} else {
			out[k] = append([]string(nil), vs...)
		}
	}
	return out
}

// ModelInteraction stores one recorded core.ModelRequest / core.ModelResponse pair.
type ModelInteraction struct {
	Request  core.ModelRequest   `json:"request"`
	Response *core.ModelResponse `json:"response,omitempty"`
	Error    string              `json:"error,omitempty"`
}

// Model wraps a core.ToolLLM to record and replay tool-calling model turns offline.
type Model struct {
	Path      string
	Mode      Mode
	Inner     core.ToolLLM
	recording bool

	mu      sync.Mutex
	entries []ModelInteraction
	cursor  int
}

var _ core.ToolLLM = (*Model)(nil)

// WrapModel opens or creates a model-level cassette at path.
func WrapModel(path string, mode Mode, inner core.ToolLLM) (*Model, error) {
	if path == "" {
		return nil, errors.New("cassette: file path is required")
	}
	if mode == "" {
		mode = ModeAuto
	}
	m := &Model{Path: path, Mode: mode, Inner: inner}
	_, statErr := os.Stat(path)
	exists := statErr == nil
	switch mode {
	case ModeRecord:
		m.recording = true
	case ModeReplay:
		if !exists {
			return nil, fmt.Errorf("cassette: replay file %s does not exist", path)
		}
		if err := m.load(); err != nil {
			return nil, err
		}
	case ModeAuto:
		if exists {
			if err := m.load(); err != nil {
				return nil, err
			}
		} else {
			m.recording = true
		}
	default:
		return nil, fmt.Errorf("cassette: unknown mode %q", mode)
	}
	return m, nil
}

func (m *Model) load() error {
	raw, err := os.ReadFile(m.Path)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, &m.entries)
}

// Save persists recorded model turns to disk (no-op in replay mode).
func (m *Model) Save() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.recording {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(m.Path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(m.entries, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.Path, append(raw, '\n'), 0o644)
}

func (m *Model) Generate(ctx context.Context, prompt string, opts ...core.Option) (string, error) {
	return m.GenerateChat(ctx, []core.Message{{Role: core.RoleUser, Content: prompt}}, opts...)
}

func (m *Model) GenerateChat(ctx context.Context, messages []core.Message, opts ...core.Option) (string, error) {
	var r core.ModelRequest
	for _, opt := range opts {
		opt(&r.Options)
	}
	for _, msg := range messages {
		r.Messages = append(r.Messages, core.ChatMessage{Role: msg.Role, Content: msg.Content, Parts: msg.Parts})
	}
	resp, err := m.GenerateWithTools(ctx, r)
	if err != nil {
		return "", err
	}
	return resp.Text, nil
}

func (m *Model) Stream(ctx context.Context, prompt string, opts ...core.Option) (<-chan string, error) {
	return m.StreamChat(ctx, []core.Message{{Role: core.RoleUser, Content: prompt}}, opts...)
}

func (m *Model) StreamChat(ctx context.Context, messages []core.Message, opts ...core.Option) (<-chan string, error) {
	text, err := m.GenerateChat(ctx, messages, opts...)
	if err != nil {
		return nil, err
	}
	ch := make(chan string, 1)
	ch <- text
	close(ch)
	return ch, nil
}

func (m *Model) GenerateWithTools(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	if !m.recording {
		m.mu.Lock()
		if m.cursor >= len(m.entries) {
			m.mu.Unlock()
			return nil, fmt.Errorf("cassette: exhausted (%d model turns)", len(m.entries))
		}
		entry := m.entries[m.cursor]
		m.cursor++
		m.mu.Unlock()
		if entry.Error != "" {
			return nil, errors.New(entry.Error)
		}
		return entry.Response, nil
	}
	if m.Inner == nil {
		return nil, errors.New("cassette: inner model is required in record mode")
	}
	resp, err := m.Inner.GenerateWithTools(ctx, req)
	entry := ModelInteraction{Request: req, Response: resp}
	if err != nil {
		entry.Error = err.Error()
	}
	m.mu.Lock()
	m.entries = append(m.entries, entry)
	m.mu.Unlock()
	return resp, err
}
