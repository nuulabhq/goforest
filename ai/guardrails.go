package ai

import (
	"context"
	"errors"
	"regexp"
	"slices"

	"github.com/nuulabhq/goforest/core"
)

// Guardrails run before every model step and before any output or tool calls
// are released. Output checks deliberately buffer streaming responses.
type Guardrails struct {
	Input  func(context.Context, string) (string, error)
	Output func(context.Context, *core.ModelResponse) error
}

var email = regexp.MustCompile(`(?i)\b[[:alnum:]._%+-]+@[[:alnum:].-]+\.[a-z]{2,}\b`)
var ssn = regexp.MustCompile(`\b[0-9]{3}-[0-9]{2}-[0-9]{4}\b`)

// MaskPII handles email and US SSN patterns. Extend Input for other formats.
func MaskPII(text string) string {
	return ssn.ReplaceAllString(email.ReplaceAllString(text, "[EMAIL]"), "[SSN]")
}
func TextPolicy(blocked *regexp.Regexp, mask bool) *Guardrails {
	check := func(_ context.Context, text string) (string, error) {
		if blocked != nil && blocked.MatchString(text) {
			return "", errors.New("text rejected by policy")
		}
		if mask {
			text = MaskPII(text)
		}
		return text, nil
	}
	return &Guardrails{Input: check, Output: func(ctx context.Context, res *core.ModelResponse) error {
		text, err := check(ctx, res.Text)
		if err != nil {
			return err
		}
		res.Text = text
		for _, call := range res.ToolCalls {
			if safe, err := check(ctx, string(call.Arguments)); err != nil || safe != string(call.Arguments) {
				return errors.New("tool arguments rejected by policy")
			}
		}
		return nil
	}}
}
func (g *Guardrails) prepare(ctx context.Context, r *core.ModelRequest) error {
	if g.Input == nil {
		return nil
	}
	var err error
	if r.System, err = g.Input(ctx, r.System); err != nil {
		return err
	}
	r.Messages = slices.Clone(r.Messages)
	for i := range r.Messages {
		m := &r.Messages[i]
		if m.Content, err = g.Input(ctx, m.Content); err != nil {
			return err
		}
		m.Parts = slices.Clone(m.Parts)
		for j, p := range m.Parts {
			if p.Type == "text" {
				if m.Parts[j].Text, err = g.Input(ctx, p.Text); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
