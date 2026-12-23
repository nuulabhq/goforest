package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

// fanOutModel asks for n slow tool calls in its first turn, then answers.
type fanOutModel struct {
	n     int
	turns atomic.Int32
}

func (m *fanOutModel) Generate(context.Context, string, ...core.Option) (string, error) {
	return "", nil
}
func (m *fanOutModel) GenerateChat(context.Context, []core.Message, ...core.Option) (string, error) {
	return "", nil
}
func (m *fanOutModel) Stream(context.Context, string, ...core.Option) (<-chan string, error) {
	return nil, nil
}
func (m *fanOutModel) StreamChat(context.Context, []core.Message, ...core.Option) (<-chan string, error) {
	return nil, nil
}
func (m *fanOutModel) GenerateWithTools(_ context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	if m.turns.Add(1) > 1 {
		return &core.ModelResponse{Text: "done", FinishReason: "stop"}, nil
	}
	calls := make([]core.ToolCall, m.n)
	for i := range calls {
		calls[i] = core.ToolCall{ID: fmt.Sprintf("c%d", i), Name: "slow", Arguments: json.RawMessage(fmt.Sprintf(`{"i":%d}`, i))}
	}
	return &core.ModelResponse{ToolCalls: calls, FinishReason: "tool_calls"}, nil
}

func slowRegistry(inFlight, peak *atomic.Int32) *tools.Registry {
	reg := tools.NewRegistry()
	_ = reg.Register(&tools.Tool{Name: "slow", Description: "sleeps 20ms",
		Execute: func(_ context.Context, in string) (string, error) {
			n := inFlight.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
			inFlight.Add(-1)
			return in, nil
		}})
	return reg
}

func TestToolCallsRunConcurrentlyInOrder(t *testing.T) {
	var inFlight, peak atomic.Int32
	start := time.Now()
	res, err := GenerateText(context.Background(), GenerateTextRequest{
		Model: &fanOutModel{n: 16}, Prompt: "go", Tools: slowRegistry(&inFlight, &peak), MaxSteps: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("16 × 20ms calls took %v; expected parallel execution (~40ms)", elapsed)
	}
	if p := peak.Load(); p < 2 || p > DefaultToolConcurrency {
		t.Fatalf("peak concurrency %d, want 2..%d", p, DefaultToolConcurrency)
	}
	if len(res.ToolResults) != 16 {
		t.Fatalf("results = %d", len(res.ToolResults))
	}
	for i, tr := range res.ToolResults {
		if tr.ToolCallID != fmt.Sprintf("c%d", i) {
			t.Fatalf("result %d is %s; results must keep call order", i, tr.ToolCallID)
		}
	}
}

func TestToolConcurrencyOneIsSequential(t *testing.T) {
	var inFlight, peak atomic.Int32
	_, err := GenerateText(context.Background(), GenerateTextRequest{
		Model: &fanOutModel{n: 4}, Prompt: "go", Tools: slowRegistry(&inFlight, &peak), MaxSteps: 3, ToolConcurrency: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if peak.Load() != 1 {
		t.Fatalf("ToolConcurrency 1 ran %d calls at once", peak.Load())
	}
}
