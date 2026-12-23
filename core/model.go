package core

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// ContentPart follows Content in order. Data contains base64 without a URI prefix.
type ContentPart struct {
	Type     string `json:"type"` // text, image, audio or file
	Text     string `json:"text,omitempty"`
	URL      string `json:"url,omitempty"`
	Data     string `json:"data,omitempty"`
	MIME     string `json:"mime,omitempty"`
	Filename string `json:"filename,omitempty"`
}

func (p ContentPart) URI() string {
	if p.URL != "" {
		return p.URL
	}
	return "data:" + p.MIME + ";base64," + p.Data
}

type ToolDelta struct {
	Index     int    `json:"index"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

// ProviderError retains the original API error across gateway routing.
type ProviderError struct {
	Status     int
	RetryAfter time.Duration
	Cause      error
}

func (e *ProviderError) Error() string { return e.Cause.Error() }
func (e *ProviderError) Unwrap() error { return e.Cause }
func (e *ProviderError) Temporary() bool {
	return e.Status == 429 || e.Status == 408 || e.Status >= 500
}
func WithReasoningEffort(v string) Option { return func(o *CallOptions) { o.ReasoningEffort = v } }
func WithThinkingBudget(v int) Option     { return func(o *CallOptions) { o.ThinkingBudget = &v } }
func WithPromptCache(key string) Option   { return func(o *CallOptions) { o.PromptCache = key } }

// ValidateParts rejects ambiguous content instead of dropping it during conversion.
func (r ModelRequest) ValidateParts(provider string) error {
	for _, m := range r.Messages {
		for _, p := range m.Parts {
			if m.Role != RoleUser {
				return errors.New("content parts require a user message")
			}
			switch p.Type {
			case "text":
				if p.Text == "" {
					return errors.New("empty text part")
				}
				continue
			case "image", "file", "audio":
			default:
				return fmt.Errorf("invalid content part %q", p.Type)
			}
			if (p.URL == "") == (p.Data == "") {
				return errors.New("provide either url or base64 data")
			}
			if p.Data != "" {
				if p.MIME == "" {
					return errors.New("inline data requires mime")
				}
				if _, err := io.Copy(io.Discard, base64.NewDecoder(base64.StdEncoding, strings.NewReader(p.Data))); err != nil {
					return errors.New("invalid base64 data")
				}
			}
			if provider == "anthropic" && p.Type == "audio" {
				return errors.New("Anthropic does not accept audio input")
			}
			if provider == "openai" && p.Type != "image" && p.URL != "" {
				return errors.New("use inline audio or file data for chat completions")
			}
		}
	}
	return nil
}
