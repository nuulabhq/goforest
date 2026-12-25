package ai

import (
	"context"
	"errors"
	"regexp"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/core"
)

type delayedProvider struct {
	*FakeModel
	opened  chan context.Context
	release chan struct{}
	partial bool
}

func (m *delayedProvider) StreamWithTools(ctx context.Context, _ core.ModelRequest) (<-chan core.ModelStreamEvent, error) {
	m.opened <- ctx
	ch := make(chan core.ModelStreamEvent, 2)
	if m.partial {
		ch <- core.ModelStreamEvent{TextDelta: "prefix"}
		ch <- core.ModelStreamEvent{Err: errors.New("interrupted")}
		return ch, nil // A terminal event is enough. No channel close required.
	}
	go func() {
		defer close(ch)
		select {
		case <-m.release:
			ch <- core.ModelStreamEvent{TextDelta: "done"}
			ch <- core.ModelStreamEvent{Response: &core.ModelResponse{Text: "done", Usage: core.Usage{InputTokens: 2, OutputTokens: 2}}}
		case <-ctx.Done():
			return
		}
	}()
	return ch, nil
}

func TestServiceStreamTimeoutLifetime(t *testing.T) {
	for _, mode := range []string{"success", "close", "deadline", "partial", "raw"} {
		t.Run(mode, func(t *testing.T) {
			m := &delayedProvider{FakeModel: NewFakeModel(), opened: make(chan context.Context, 2), release: make(chan struct{}), partial: mode == "partial"}
			backup := NewFakeModel().RespondText("must not replay")
			timeout := time.Second
			if mode == "deadline" {
				timeout = 40 * time.Millisecond
			}
			mc := ModelConfig{Model: m, Timeout: timeout, Pricing: &Pricing{InputPerMillion: 1, OutputPerMillion: 1}}
			if mode == "partial" {
				mc.Fallback = "backup"
			}
			store := &MemoryTenantBudgetStore{}
			svc := NewServiceWithConfig(ModuleConfig{DefaultModel: "m", Models: map[string]ModelConfig{"m": mc, "backup": {Model: backup}}, Defaults: DefaultsConfig{ContextBudget: fixedWindow(5, 5), TenantBudget: &TenantBudget{Store: store, Limit: Budget{MaxTotalTokens: 20}}}})
			ctx := WithBudgetTenant(t.Context(), "a")
			if mode == "raw" {
				llm, err := svc.ModelByName("m")
				if err != nil {
					t.Fatal(err)
				}
				stream, err := llm.(core.ToolStreamer).StreamWithTools(ctx, core.ModelRequest{})
				if err != nil {
					t.Fatal(err)
				}
				attempt := <-m.opened
				if attempt.Err() != nil {
					t.Fatal("cancelled on open")
				}
				close(m.release)
				if ev := <-stream; ev.TextDelta != "done" {
					t.Fatalf("lost delta %+v", ev)
				}
				if ev := <-stream; ev.Response == nil {
					t.Fatal("lost response")
				}
				if _, ok := <-stream; ok {
					t.Fatal("stream still open")
				}
				if attempt.Err() == nil {
					t.Fatal("attempt context leaked")
				}
				return
			}
			stream, err := svc.StreamText(ctx, ServiceGenerateRequest{})
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			var attempt context.Context
			select {
			case attempt = <-m.opened:
			case <-time.After(time.Second):
				t.Fatal("stream did not open")
			}
			if mode == "success" {
				if attempt.Err() != nil {
					t.Fatal("cancelled on open")
				}
				close(m.release)
			}
			if mode == "close" {
				stream.Close()
			}
			select {
			case <-stream.Done():
			case <-time.After(2 * time.Second):
				t.Fatal("wait did not finish")
			}
			res, err := stream.Wait()
			stats := svc.Stats()["m"]
			b := store.Balance("a")
			if stats.Calls != 1 || b.Attempts != 1 || b.Held.Usage.TotalTokens != 0 || attempt.Err() == nil || backup.CallCount() != 0 {
				t.Fatalf("leak or replay: %v %+v %+v", err, stats, b)
			}
			switch mode {
			case "success":
				if err != nil || res.Text != "done" || stats.Usage.TotalTokens != 4 || stats.Errors != 0 || stats.TotalCostUS == 0 {
					t.Fatalf("stream result %v %+v %+v", err, res, stats)
				}
			default:
				if err == nil || stats.Errors != 1 || stats.Usage.TotalTokens != 10 || b.EstimatedAttempts != 1 {
					t.Fatalf("failed stream %v %+v %+v", err, stats, b)
				}
				if mode == "close" && !errors.Is(err, context.Canceled) || mode == "deadline" && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestServiceObjectPolicyAndAccounting(t *testing.T) {
	type answer struct{ Value string }
	u := core.Usage{InputTokens: 2, OutputTokens: 3}
	model := NewFakeModel().RespondJSON(answer{"hello"}, u).RespondJSON(answer{"world"}, u).RespondText("malformed", u).RespondJSON(answer{"deny"}, u)
	svc := NewServiceWithConfig(ModuleConfig{Models: map[string]ModelConfig{"default": {Model: model, Pricing: &Pricing{InputPerMillion: 1, OutputPerMillion: 2}}}, Defaults: DefaultsConfig{Guardrails: TextPolicy(regexp.MustCompile("deny"), true), MaxOutputTokens: 27}})
	req := GenerateObjectRequest[answer]{Prompt: "a@b.org"}
	obj, err := GenerateObjectWithService(t.Context(), svc, "", req)
	if err != nil || obj.Object.Value != "hello" || obj.CostUSD == 0 {
		t.Fatalf("object %v %+v", err, obj)
	}
	stream, err := StreamObjectWithService(t.Context(), svc, "", req)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	obj, err = stream.Wait()
	if err != nil || obj.Object.Value != "world" || obj.CostUSD == 0 {
		t.Fatalf("stream object %v %+v", err, obj)
	}
	if partial := <-stream.PartialStream; partial.Value != "world" {
		t.Fatal("missing accepted object")
	}
	for range 2 {
		if _, err := GenerateObjectWithService(t.Context(), svc, "", req); err == nil {
			t.Fatal("decoding or policy error accepted")
		}
	}
	req.Prompt = "deny"
	if _, err := GenerateObjectWithService(t.Context(), svc, "", req); err == nil {
		t.Fatal("input guard bypassed")
	}
	for _, r := range model.Calls() {
		if r.Options.MaxTokens != 27 || r.Messages[0].Content != "[EMAIL]" {
			t.Fatalf("defaults dropped %+v", r)
		}
	}
	stat := svc.Stats()["default"]
	if model.CallCount() != 4 || stat.Calls != 5 || stat.Errors != 3 || stat.Usage.TotalTokens != 20 || stat.TotalCostUS == 0 {
		t.Fatalf("wrong logical totals %+v", stat)
	}
}

func TestServiceBudgetAcrossModes(t *testing.T) {
	type answer struct{ Value string }
	u := core.Usage{InputTokens: 2, OutputTokens: 3}
	m := NewFakeModel()
	for range 4 {
		m.RespondJSON(answer{"ok"}, u)
	}
	s := NewServiceWithConfig(ModuleConfig{Models: map[string]ModelConfig{"default": {Model: m}}, Defaults: DefaultsConfig{Budget: &Budget{MaxTotalTokens: 4}}})
	_, err := s.GenerateText(t.Context(), ServiceGenerateRequest{})
	if !errors.Is(err, ErrBudgetExceeded) {
		t.Fatal(err)
	}
	_, err = GenerateObjectWithService(t.Context(), s, "", GenerateObjectRequest[answer]{})
	if !errors.Is(err, ErrBudgetExceeded) {
		t.Fatal(err)
	}
	stream, err := s.StreamText(t.Context(), ServiceGenerateRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	res, err := stream.Wait()
	if !errors.Is(err, ErrBudgetExceeded) || res == nil || res.StoppedBy != "budget" {
		t.Fatalf("stream %v %+v", err, res)
	}
	obj, err := StreamObjectWithService(t.Context(), s, "", GenerateObjectRequest[answer]{})
	if err != nil {
		t.Fatal(err)
	}
	defer obj.Close()
	if _, err := obj.Wait(); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatal(err)
	}
	if st := s.Stats()["default"]; st.Calls != 4 || st.Errors != 4 || st.Usage.TotalTokens != 20 {
		t.Fatalf("wrong totals %+v", st)
	}
}
