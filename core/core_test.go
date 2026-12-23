package core

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCallOptions(t *testing.T) {
	var opts CallOptions
	if opts.HasTemperature() {
		t.Fatal("zero CallOptions should not report HasTemperature")
	}

	// Explicit zero temperature via WithTemperature(0) must be respected.
	for _, fn := range []Option{
		WithTemperature(0),
		WithMaxTokens(512),
		WithTopP(0.9),
		WithStopSequences("END", "STOP"),
		WithPresencePenalty(0.5),
		WithFrequencyPenalty(0.25),
		WithReasoningEffort("high"),
		WithThinkingBudget(1024),
		WithPromptCache("cache-key-1"),
	} {
		fn(&opts)
	}

	if !opts.HasTemperature() || opts.Temperature != 0 {
		t.Fatalf("expected Temperature=0 with HasTemperature=true, got %+v", opts)
	}
	if opts.MaxTokens != 512 || opts.TopP != 0.9 {
		t.Fatalf("unexpected token/topP options: %+v", opts)
	}
	if len(opts.StopSequences) != 2 || opts.StopSequences[0] != "END" {
		t.Fatalf("unexpected stop sequences: %+v", opts.StopSequences)
	}
	if opts.PresencePenalty != 0.5 || opts.FrequencyPenalty != 0.25 {
		t.Fatalf("unexpected penalties: %+v", opts)
	}
	if opts.ReasoningEffort != "high" || opts.ThinkingBudget == nil || *opts.ThinkingBudget != 1024 {
		t.Fatalf("unexpected reasoning options: %+v", opts)
	}
	if opts.PromptCache != "cache-key-1" {
		t.Fatalf("unexpected prompt cache: %q", opts.PromptCache)
	}

	// Struct literal with positive Temperature remains backwards-compatible.
	direct := CallOptions{Temperature: 0.7}
	if !direct.HasTemperature() {
		t.Fatal("positive struct literal Temperature should report HasTemperature")
	}
}

func TestContentPartURI(t *testing.T) {
	urlPart := ContentPart{Type: "image", URL: "https://example.com/a.png"}
	if got := urlPart.URI(); got != "https://example.com/a.png" {
		t.Fatalf("URI() = %q", got)
	}
	inline := ContentPart{Type: "image", MIME: "image/png", Data: "YWJj"}
	if got := inline.URI(); got != "data:image/png;base64,YWJj" {
		t.Fatalf("URI() = %q", got)
	}
}

func TestProviderError(t *testing.T) {
	cause := errors.New("rate limited")
	pe := &ProviderError{Status: 429, RetryAfter: 2 * time.Second, Cause: cause}
	if pe.Error() != "rate limited" {
		t.Fatalf("Error() = %q", pe.Error())
	}
	if !errors.Is(pe, cause) {
		t.Fatal("Unwrap did not match cause")
	}
	for _, status := range []int{408, 429, 500, 502, 503} {
		if !(&ProviderError{Status: status, Cause: cause}).Temporary() {
			t.Errorf("status %d should be Temporary", status)
		}
	}
	for _, status := range []int{400, 401, 403, 404, 422} {
		if (&ProviderError{Status: status, Cause: cause}).Temporary() {
			t.Errorf("status %d should not be Temporary", status)
		}
	}
}

func TestValidateParts(t *testing.T) {
	validB64 := base64.StdEncoding.EncodeToString([]byte("hello"))

	cases := []struct {
		name     string
		provider string
		msgs     []ChatMessage
		wantErr  string
	}{
		{
			name:     "valid text and inline image",
			provider: "openai",
			msgs: []ChatMessage{{
				Role: RoleUser,
				Parts: []ContentPart{
					{Type: "text", Text: "describe"},
					{Type: "image", MIME: "image/png", Data: validB64},
				},
			}},
		},
		{
			name:     "non-user role rejected",
			provider: "openai",
			msgs:     []ChatMessage{{Role: RoleAssistant, Parts: []ContentPart{{Type: "text", Text: "hi"}}}},
			wantErr:  "user message",
		},
		{
			name:     "empty text rejected",
			provider: "openai",
			msgs:     []ChatMessage{{Role: RoleUser, Parts: []ContentPart{{Type: "text"}}}},
			wantErr:  "empty text",
		},
		{
			name:     "unknown type rejected",
			provider: "openai",
			msgs:     []ChatMessage{{Role: RoleUser, Parts: []ContentPart{{Type: "video", URL: "https://x"}}}},
			wantErr:  "invalid content part",
		},
		{
			name:     "missing url and data",
			provider: "openai",
			msgs:     []ChatMessage{{Role: RoleUser, Parts: []ContentPart{{Type: "image"}}}},
			wantErr:  "either url or base64",
		},
		{
			name:     "both url and data",
			provider: "openai",
			msgs:     []ChatMessage{{Role: RoleUser, Parts: []ContentPart{{Type: "image", URL: "https://x", Data: validB64, MIME: "image/png"}}}},
			wantErr:  "either url or base64",
		},
		{
			name:     "inline missing mime",
			provider: "openai",
			msgs:     []ChatMessage{{Role: RoleUser, Parts: []ContentPart{{Type: "image", Data: validB64}}}},
			wantErr:  "requires mime",
		},
		{
			name:     "invalid base64",
			provider: "openai",
			msgs:     []ChatMessage{{Role: RoleUser, Parts: []ContentPart{{Type: "image", MIME: "image/png", Data: "!!!not-base64!!!"}}}},
			wantErr:  "invalid base64",
		},
		{
			name:     "anthropic rejects audio",
			provider: "anthropic",
			msgs:     []ChatMessage{{Role: RoleUser, Parts: []ContentPart{{Type: "audio", MIME: "audio/wav", Data: validB64}}}},
			wantErr:  "Anthropic does not accept audio",
		},
		{
			name:     "openai rejects file URL",
			provider: "openai",
			msgs:     []ChatMessage{{Role: RoleUser, Parts: []ContentPart{{Type: "file", URL: "https://example.com/a.pdf"}}}},
			wantErr:  "inline audio or file",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := (ModelRequest{Messages: tc.msgs}).ValidateParts(tc.provider)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}
