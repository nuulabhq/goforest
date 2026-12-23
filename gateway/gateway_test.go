package gateway_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/gateway"
)

type stubProviderLLM struct {
	reply   string
	err     error
	calls   *int32
	lastKey string
}

func (s *stubProviderLLM) Generate(ctx context.Context, prompt string, opts ...core.Option) (string, error) {
	if s.calls != nil {
		atomic.AddInt32(s.calls, 1)
	}
	if s.err != nil {
		return "", s.err
	}
	return s.reply, nil
}

func (s *stubProviderLLM) GenerateChat(ctx context.Context, msgs []core.Message, opts ...core.Option) (string, error) {
	return s.Generate(ctx, "", opts...)
}

func (s *stubProviderLLM) Stream(ctx context.Context, prompt string, opts ...core.Option) (<-chan string, error) {
	ch := make(chan string, 1)
	if s.err != nil {
		close(ch)
		return nil, s.err
	}
	ch <- s.reply
	close(ch)
	return ch, nil
}

func (s *stubProviderLLM) StreamChat(ctx context.Context, msgs []core.Message, opts ...core.Option) (<-chan string, error) {
	return s.Stream(ctx, "", opts...)
}

func (s *stubProviderLLM) GenerateWithTools(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	if s.calls != nil {
		atomic.AddInt32(s.calls, 1)
	}
	if s.err != nil {
		return nil, s.err
	}
	return &core.ModelResponse{
		Text:  s.reply,
		Usage: core.Usage{InputTokens: 5, OutputTokens: 5, TotalTokens: 10},
	}, nil
}

func TestGateway_RoutingFallbacksAndBYOK(t *testing.T) {
	var primaryCalls, fallbackCalls int32

	gw := gateway.New(gateway.Config{
		AllowBYOKFallback: true,
		Providers: []gateway.ProviderConfig{
			{
				Name:      "openai",
				APIKey:    "platform-openai-key",
				BYOKKey:   "bad-byok-key",
				CostPer1K: 0.005,
				Factory: func(model, key string) core.LLM {
					if key == "bad-byok-key" {
						return &stubProviderLLM{err: errors.New("401 invalid byok"), calls: &primaryCalls}
					}
					return &stubProviderLLM{reply: "openai-platform:" + model, calls: &primaryCalls}
				},
			},
			{
				Name:      "anthropic",
				APIKey:    "anth-key",
				CostPer1K: 0.002,
				Factory: func(model, key string) core.LLM {
					return &stubProviderLLM{reply: "anthropic:" + model, calls: &fallbackCalls}
				},
			},
		},
	})

	// Test BYOK fallback to platform key
	m := gw.Model("openai/gpt-4o")
	resp, err := m.GenerateWithTools(context.Background(), core.ModelRequest{
		Messages: []core.ChatMessage{{Role: core.RoleUser, Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("expected BYOK fallback to succeed, got %v", err)
	}
	if resp.Text != "openai-platform:gpt-4o" {
		t.Fatalf("unexpected response: %q", resp.Text)
	}

	// Test strict Only allowlist + model Fallbacks when primary errors
	gw2 := gateway.New(gateway.Config{
		Providers: []gateway.ProviderConfig{
			{
				Name:   "openai",
				APIKey: "k",
				Factory: func(model, key string) core.LLM {
					return &stubProviderLLM{err: errors.New("429 rate limited")}
				},
			},
			{
				Name:   "anthropic",
				APIKey: "k",
				Factory: func(model, key string) core.LLM {
					return &stubProviderLLM{reply: "fallback-ok:" + model}
				},
			},
		},
	})

	routed := gw2.Model("openai/gpt-4o", gateway.RoutingOptions{
		Fallbacks: []string{"anthropic/claude-3-5-sonnet-20241022"},
	})
	out, err := routed.Generate(context.Background(), "hello")
	if err != nil {
		t.Fatalf("expected fallback to succeed, got %v", err)
	}
	if out != "fallback-ok:claude-3-5-sonnet-20241022" {
		t.Fatalf("unexpected fallback output: %q", out)
	}

	stats := gw2.Stats()
	if stats["openai"].Failures != 1 || stats["anthropic"].Successes != 1 {
		t.Fatalf("unexpected gateway stats: %+v", stats)
	}
}
