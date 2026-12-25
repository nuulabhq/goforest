package ai

import (
	"context"
	"errors"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

func fixedWindow(input, output int) *ContextBudget {
	return &ContextBudget{MaxTokens: input + output, ReserveOutputTokens: output, CountTokens: func(context.Context, core.ModelRequest) (int, error) { return input, nil }}
}

func TestContextBudgetCountsFullRequestAndTrimsEvidence(t *testing.T) {
	model := NewFakeModel().RespondJSON(map[string]string{"answer": "yes"})
	reg := tools.NewRegistry()
	if err := reg.Register(tools.Build("find").Description("lookup").Handler(func(context.Context, string) (string, error) { return "ok", nil }).Create()); err != nil {
		t.Fatal(err)
	}
	counts := 0
	req := GenerateTextRequest{
		Model: model, System: "trusted", Prompt: "question", Tools: reg, Output: ObjectOutput[struct{ Answer string }](),
		DynamicContext: &DynamicContextConfig{Retriever: ContextRetrieverFunc(func(context.Context, string, int) ([]ContextChunk, error) {
			return []ContextChunk{{Text: "first", Source: "notes", Revision: "r2", Start: 3, End: 9}, {Text: "second"}}, nil
		})},
		ContextBudget: &ContextBudget{MaxTokens: 50, ReserveOutputTokens: 10, CountTokens: func(_ context.Context, r core.ModelRequest) (int, error) {
			counts++
			if !strings.Contains(r.System, "trusted") || strings.Contains(r.System, "first") || len(r.Tools) != 1 || r.ResponseFormat == nil || r.Options.MaxTokens != 10 || r.Messages[len(r.Messages)-1].Content != "question" {
				t.Fatalf("incomplete request %+v", r)
			}
			if strings.Contains(r.Messages[0].Content, "second") {
				return 41, nil
			}
			return 40, nil
		}},
	}
	res, err := GenerateText(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	call := model.LastCall()
	if counts < 2 || len(res.Messages) != 2 || len(call.Messages) != 2 || call.Messages[0].Role != core.RoleUser {
		t.Fatalf("unexpected evidence %+v", call.Messages)
	}
	for _, fragment := range []string{"first", `"revision":"r2"`, `"start":3`, `"end":9`} {
		if !strings.Contains(call.Messages[0].Content, fragment) {
			t.Errorf("missing %s in %q", fragment, call.Messages[0].Content)
		}
	}
	req.ContextBudget.MaxTokens = 49
	_, err = GenerateText(t.Context(), req)
	if !errors.Is(err, ErrContextExceeded) || model.CallCount() != 1 {
		t.Fatalf("oversize sent: %v calls %d", err, model.CallCount())
	}
}

func TestContextBudgetPreservesToolsAndRedactsRetrieval(t *testing.T) {
	history := []core.ChatMessage{
		{Role: core.RoleSystem, Content: "directive"},
		{Role: core.RoleUser, Content: strings.Repeat("old ", 100)},
		{Role: core.RoleAssistant, Content: "old answer"},
		{Role: core.RoleUser, Content: "a@b.com"},
		{Role: core.RoleAssistant, ToolCalls: []core.ToolCall{{Name: "test", ID: "1"}}},
		{Role: core.RoleTool, ToolCallID: "1", Content: "result"},
	}
	model := NewFakeModel().RespondText("ok")
	_, err := GenerateText(t.Context(), GenerateTextRequest{
		Model: model, Messages: history, Guardrails: TextPolicy(nil, true),
		DynamicContext: &DynamicContextConfig{Retriever: ContextRetrieverFunc(func(_ context.Context, query string, _ int) ([]ContextChunk, error) {
			if query != "[EMAIL]" {
				t.Errorf("query not masked: %s", query)
			}
			return []ContextChunk{{Text: "x@y.org"}}, nil
		})},
		Compaction:    &CompactionConfig{KeepRecent: 1},
		ContextBudget: &ContextBudget{MaxTokens: 6, ReserveOutputTokens: 1, CountTokens: func(_ context.Context, r core.ModelRequest) (int, error) { return len(r.Messages), nil }},
	})
	if err != nil {
		t.Fatal(err)
	}
	msgs := model.LastCall().Messages
	if len(msgs) != 5 || msgs[0].Role != core.RoleSystem || msgs[0].Content != "directive" || !strings.Contains(msgs[1].Content, "[EMAIL]") || msgs[2].Content != "[EMAIL]" || msgs[3].ToolCalls[0].ID != msgs[4].ToolCallID || history[3].Content != "a@b.com" {
		t.Fatalf("unexpected history %+v", msgs)
	}
}

func TestToolSelectionEnforcedBeforeBatch(t *testing.T) {
	for _, active := range [][]string{{}, {"weather"}, nil} {
		reg := tools.NewRegistry()
		var calls atomic.Int32
		for _, name := range []string{"weather", "sql"} {
			err := reg.Register(tools.Build(name).Description(name).Handler(func(context.Context, string) (string, error) { calls.Add(1); return "ok", nil }).Create())
			if err != nil {
				t.Fatal(err)
			}
		}
		model := NewFakeModel(FakeStep{ToolCalls: []core.ToolCall{{ID: "1", Name: "weather"}, {ID: "2", Name: "sql"}}})
		_, err := GenerateText(t.Context(), GenerateTextRequest{Model: model, Prompt: "weather", Tools: reg,
			DynamicTools: &DynamicToolsConfig{Embedder: keywordEmbedder{}, TopK: 1, Pinned: []string{"missing"}},
			PrepareStep: func(context.Context, PrepareStepContext) PrepareStepResult {
				return PrepareStepResult{ActiveTools: active}
			},
		})
		if !errors.Is(err, ErrToolNotOffered) || calls.Load() != 0 {
			t.Fatalf("active %v: calls %d err %v", active, calls.Load(), err)
		}
		want := 1
		if active != nil && len(active) == 0 {
			want = 0
		}
		if len(model.LastCall().Tools) != want {
			t.Fatal(model.LastCall().Tools)
		}
	}
}

func TestTenantBudgetConcurrentHoldsAndReconciliation(t *testing.T) {
	store := &MemoryTenantBudgetStore{}
	ctx := WithBudgetTenant(t.Context(), "a")
	entered, release := make(chan struct{}), make(chan struct{})
	model := NewFakeModel().RespondFunc(func(ctx context.Context, _ core.ModelRequest) (*core.ModelResponse, error) {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return &core.ModelResponse{Text: "ok", Usage: core.Usage{InputTokens: 2, OutputTokens: 1}}, nil
	}).RespondText("tenant b", core.Usage{InputTokens: 1, OutputTokens: 1}).RespondText("a again", core.Usage{InputTokens: 1, OutputTokens: 1})
	req := GenerateTextRequest{Model: model, Prompt: "ok", ContextBudget: fixedWindow(6, 4), TenantBudget: &TenantBudget{Store: store, Limit: Budget{MaxTotalTokens: 13}}}
	if _, err := GenerateText(t.Context(), req); err == nil || model.CallCount() != 0 {
		t.Fatal("unbound tenant accepted")
	}
	done := make(chan error, 1)
	go func() { _, err := GenerateText(ctx, req); done <- err }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("attempt never started")
	}
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			if _, err := GenerateText(ctx, req); !errors.Is(err, ErrBudgetExceeded) {
				t.Errorf("second reservation: %v", err)
			}
		})
	}
	wg.Wait()
	if store.Balance("a").Held.Usage.TotalTokens != 10 || model.CallCount() != 1 {
		t.Fatal("oversubscribed")
	}
	if _, err := GenerateText(WithBudgetTenant(t.Context(), "b"), req); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := GenerateText(ctx, req); err != nil {
		t.Fatal(err)
	}
	b := store.Balance("a")
	if b.Held.Usage.TotalTokens != 0 || b.Spent.Usage.TotalTokens != 5 || b.Attempts != 2 || b.EstimatedAttempts != 0 {
		t.Fatalf("%+v", b)
	}
}

func TestTenantBudgetPricesEachAttemptAndRetainsUnknown(t *testing.T) {
	for _, limit := range []int{25, 30} {
		store := &MemoryTenantBudgetStore{}
		primary := NewFakeModel().RespondError(errors.New("retry")).RespondError(errors.New("down"))
		backup := NewFakeModel().RespondText("ok", core.Usage{InputTokens: 2, OutputTokens: 1})
		service := NewServiceWithConfig(ModuleConfig{DefaultModel: "a", Models: map[string]ModelConfig{
			"a": {Model: primary, Pricing: &Pricing{InputPerMillion: 1, OutputPerMillion: 1}, Retries: 1, RetryDelay: time.Microsecond, Fallback: "b"},
			"b": {Model: backup, Pricing: &Pricing{InputPerMillion: 2, OutputPerMillion: 4}},
		}, Defaults: DefaultsConfig{TenantBudget: &TenantBudget{Store: store, Limit: Budget{MaxTotalTokens: limit, MaxCostUSD: 1}}, ContextBudget: fixedWindow(6, 4)}})
		res, err := service.GenerateText(WithBudgetTenant(t.Context(), "t"), ServiceGenerateRequest{})
		stat := service.Stats()["a"]
		balance := store.Balance("t")
		if primary.CallCount() != 2 || stat.Calls != 1 || balance.EstimatedAttempts != 2 || balance.Held.Usage.TotalTokens != 0 {
			t.Fatalf("bad attempts %+v %+v", stat, balance)
		}
		if limit == 25 {
			if !errors.Is(err, ErrBudgetExceeded) || backup.CallCount() != 0 || stat.Errors != 1 || stat.Usage.TotalTokens != 20 || res == nil || res.StoppedBy != "budget" {
				t.Fatalf("fallback proceeded %v %+v %+v", err, stat, res)
			}
		} else if err != nil || stat.Fallbacks != 1 || stat.Errors != 0 || stat.Usage.TotalTokens != 23 || math.Abs(stat.TotalCostUS-0.000028) > 1e-12 || balance.Spent.CostUSD != res.CostUSD {
			t.Fatalf("cost mismatch %v %+v %+v", err, stat, balance)
		}
	}
}

func TestTenantBudgetMissingPriceAndUnknownUsage(t *testing.T) {
	store := &MemoryTenantBudgetStore{}
	model := NewFakeModel().RespondText("no usage")
	ctx := WithBudgetTenant(t.Context(), "a")
	req := GenerateTextRequest{Model: model, TenantBudget: &TenantBudget{Store: store, Limit: Budget{MaxCostUSD: 0.001}}, ContextBudget: fixedWindow(6, 4)}
	if _, err := GenerateText(ctx, req); err == nil || model.CallCount() != 0 {
		t.Fatal("missing pricing accepted")
	}
	req.Pricing = &Pricing{InputPerMillion: 1, OutputPerMillion: 1}
	res, err := GenerateText(ctx, req)
	if err != nil || res.Usage.TotalTokens != 10 || store.Balance("a").EstimatedAttempts != 1 {
		t.Fatalf("unknown usage refunded: %v %+v", err, res)
	}
}

func TestTenantBudgetSettlementIsIdempotentAndRecordsOverage(t *testing.T) {
	store := &MemoryTenantBudgetStore{}
	maximum := Budget{MaxTotalTokens: 10}
	hold, err := store.Reserve(t.Context(), "a", maximum, BudgetCharge{Usage: core.Usage{InputTokens: 2, OutputTokens: 3, TotalTokens: 5}})
	if err != nil {
		t.Fatal(err)
	}
	charge := BudgetCharge{Usage: core.Usage{InputTokens: 9, OutputTokens: 3, TotalTokens: 12}}
	for range 2 {
		if err := hold.Settle(t.Context(), charge); !errors.Is(err, ErrBudgetExceeded) {
			t.Fatalf("expected overage: %v", err)
		}
	}
	balance := store.Balance("a")
	if balance.Held != (BudgetCharge{}) || balance.Spent != charge || balance.Attempts != 1 {
		t.Fatalf("wrong settlement %+v", balance)
	}
	if _, err := store.Reserve(t.Context(), "a", maximum, BudgetCharge{Usage: core.Usage{TotalTokens: 1}}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatal(err)
	}
}
