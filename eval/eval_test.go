package eval

import (
	"context"
	"regexp"
	"testing"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
)

type echo struct{ core.LLM }

func (echo) GenerateChat(_ context.Context, m []core.Message, _ ...core.Option) (string, error) {
	return m[len(m)-1].Content, nil
}
func TestGatesAndPolicy(t *testing.T) {
	results, err := Compare(t.Context(), []Case{{"hello", "hello"}, {"other", "hello"}}, []Variant{{Model: echo{}}}, Exact, 0.8)
	if len(results) != 1 || results[0].Mean != 0.5 || err == nil {
		t.Fatal(results, err)
	}
	req := ai.GenerateTextRequest{Model: echo{}, Prompt: "mail me@example.com", Guardrails: ai.TextPolicy(regexp.MustCompile("forbidden"), true)}
	res, err := ai.GenerateText(t.Context(), req)
	if err != nil || res.Text != "mail [EMAIL]" {
		t.Fatal(res, err)
	}
	req.Prompt = "forbidden"
	if _, err := ai.GenerateText(t.Context(), req); err == nil {
		t.Fatal("not blocked")
	}
}
