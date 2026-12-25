package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nuulabhq/goforest/core"
)

// ErrContextExceeded indicates that the protected part of a request and the
// output allowance cannot fit. The provider has not been called.
var ErrContextExceeded = errors.New("ai: context window exceeded")

// ContextBudget bounds the complete request for each provider attempt. Set a
// model-specific CountTokens for accurate accounting of chat framing and media.
type ContextBudget struct {
	MaxTokens int
	// ReserveOutputTokens supplies the output limit when Options.MaxTokens is
	// unset. A larger explicit limit is also fully reserved.
	ReserveOutputTokens int
	CountTokens         func(context.Context, core.ModelRequest) (int, error)
}

func (b *ContextBudget) count(ctx context.Context, model core.LLM, req core.ModelRequest) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var n int
	var err error
	if b != nil && b.CountTokens != nil {
		n, err = b.CountTokens(ctx, req)
	} else {
		// Include framing, all content parts, output and tool schemas, prior
		// calls and results. A byte estimate is intentionally pessimistic.
		data, marshalErr := json.Marshal(req)
		if marshalErr != nil {
			return 0, fmt.Errorf("ai: serializing model request: %w", marshalErr)
		}
		if counter, ok := model.(core.TokenCounter); ok {
			n, err = counter.CountTokens(ctx, string(data))
		} else {
			n = len(data)
		}
	}
	if err != nil {
		return 0, fmt.Errorf("ai: counting model request: %w", err)
	}
	if n <= 0 {
		return 0, errors.New("ai: request token count must be positive")
	}
	return n, nil
}

// Evidence is ephemeral. Insert it before the latest question and never
// between an assistant's tool calls and the replies to those calls.
func withEvidence(history []core.ChatMessage, header string, evidence []ContextChunk) []core.ChatMessage {
	if len(evidence) == 0 {
		return history
	}
	at := len(history)
	for at > 0 && history[at-1].Role != core.RoleUser {
		at--
	}
	if at == 0 {
		return history
	}
	at--
	out := make([]core.ChatMessage, 0, len(history)+1)
	out = append(out, history[:at]...)
	out = append(out, core.ChatMessage{Role: core.RoleUser, Content: formatDynamicContext(header, evidence)})
	return append(out, history[at:]...)
}

// fitRequest runs after input policy, dynamic tool selection and schema
// generation. All compaction here is local, so checking a fallback cannot
// incur a hidden extra generation.
func (a *ToolLoopAgent) fitRequest(ctx context.Context, model core.LLM, req core.ModelRequest, chunks []ContextChunk, budget *ContextBudget) (core.ModelRequest, int, error) {
	var header string
	if dc := a.cfg.DynamicContext; dc != nil {
		header = dc.Header
	}
	history := req.Messages
	if budget == nil && a.cfg.TenantBudget == nil {
		req.Messages = withEvidence(history, header, chunks)
		return req, 0, nil
	}
	window, output := 0, req.Options.MaxTokens
	if budget != nil {
		if budget.MaxTokens < 0 || budget.ReserveOutputTokens < 0 {
			return req, 0, errors.New("ai: invalid context budget")
		}
		window = budget.MaxTokens
		output = max(output, budget.ReserveOutputTokens)
		if req.Options.MaxTokens <= 0 {
			req.Options.MaxTokens = output
		}
	}
	if output <= 0 {
		return req, 0, errors.New("ai: context and tenant budgets require an output token limit")
	}
	if window > 0 && output >= window {
		return req, 0, ErrContextExceeded
	}
	try := func() (int, bool, error) {
		req.Messages = withEvidence(history, header, chunks)
		n, err := budget.count(ctx, model, req)
		return n, window == 0 || n <= window-output, err
	}
	n, fits, err := try()
	if err != nil || fits {
		return req, n, err
	}
	var compact CompactionConfig
	if a.cfg.Compaction != nil {
		compact.KeepRecent = a.cfg.Compaction.KeepRecent
	}
	if reduced, ok := compactHistory(ctx, history, compact); ok {
		history = reduced
		n, fits, err = try()
		if err != nil || fits {
			return req, n, err
		}
		// Keep complete recent messages. Drop an overlong extractive summary.
		i := 0
		for i < len(history) && history[i].Role == core.RoleSystem {
			i++
		}
		history = slices.Delete(history, i, i+1)
		n, fits, err = try()
		if err != nil || fits {
			return req, n, err
		}
	}
	// Keep the largest fitting prefix of the ranked retrieval results.
	if len(chunks) > 0 {
		all := chunks
		lo, hi := 0, len(all)-1
		for lo < hi {
			mid := (lo + hi + 1) / 2
			chunks = all[:mid]
			_, fits, err = try()
			if err != nil {
				return req, 0, err
			}
			if fits {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		chunks = all[:lo]
		n, fits, err = try()
		if err != nil || fits {
			return req, n, err
		}
	}
	return req, n, fmt.Errorf("%w: %d input plus %d output exceeds %d", ErrContextExceeded, n, output, window)
}
