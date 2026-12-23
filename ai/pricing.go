package ai

import (
	"errors"
	"fmt"

	"github.com/nuulabhq/goforest/core"
)

// ErrBudgetExceeded is returned when an AI generation run exceeds its configured
// USD cost or token budget.
var ErrBudgetExceeded = errors.New("ai: budget exceeded")

// Pricing defines per-million-token USD pricing for a language model.
type Pricing struct {
	// InputPerMillion is the USD cost per 1,000,000 non-cached input tokens.
	InputPerMillion float64 `json:"input_per_million"`
	// OutputPerMillion is the USD cost per 1,000,000 output tokens.
	OutputPerMillion float64 `json:"output_per_million"`
	// CachedInputPerMillion is the USD cost per 1,000,000 cached-read input tokens.
	CachedInputPerMillion float64 `json:"cached_input_per_million,omitempty"`
	// CacheWritePerMillion is the USD cost per 1,000,000 cache-write input tokens.
	CacheWritePerMillion float64 `json:"cache_write_per_million,omitempty"`
}

// Calculate computes the estimated USD cost for the given token usage.
func (p *Pricing) Calculate(u core.Usage) float64 {
	if p == nil {
		return 0
	}
	nonCachedIn := u.InputTokens
	if u.CacheReadTokens > 0 && u.CacheReadTokens <= nonCachedIn {
		nonCachedIn -= u.CacheReadTokens
	}
	cost := (float64(nonCachedIn) / 1_000_000.0) * p.InputPerMillion
	cost += (float64(u.OutputTokens) / 1_000_000.0) * p.OutputPerMillion
	if u.CacheReadTokens > 0 {
		rate := p.CachedInputPerMillion
		if rate == 0 {
			rate = p.InputPerMillion
		}
		cost += (float64(u.CacheReadTokens) / 1_000_000.0) * rate
	}
	if u.CacheWriteTokens > 0 && p.CacheWritePerMillion > 0 {
		cost += (float64(u.CacheWriteTokens) / 1_000_000.0) * p.CacheWritePerMillion
	}
	return cost
}

// Budget configures hard spend and token caps for an AI call or agent run.
type Budget struct {
	// MaxCostUSD aborts the run once cumulative cost exceeds this USD amount.
	MaxCostUSD float64 `json:"max_cost_usd,omitempty"`
	// MaxTotalTokens aborts the run once cumulative total tokens exceed this limit.
	MaxTotalTokens int `json:"max_total_tokens,omitempty"`
	// MaxInputTokens aborts the run once cumulative input tokens exceed this limit.
	MaxInputTokens int `json:"max_input_tokens,omitempty"`
	// MaxOutputTokens aborts the run once cumulative output tokens exceed this limit.
	MaxOutputTokens int `json:"max_output_tokens,omitempty"`
}

// BudgetExceededError describes which budget ceiling was breached.
type BudgetExceededError struct {
	Reason     string
	SpentUSD   float64
	LimitUSD   float64
	Tokens     int
	TokenLimit int
}

func (e *BudgetExceededError) Error() string {
	return fmt.Sprintf("ai: budget exceeded (%s)", e.Reason)
}

func (e *BudgetExceededError) Unwrap() error {
	return ErrBudgetExceeded
}

// Check returns a *BudgetExceededError if costUSD or usage violates any configured limit.
func (b *Budget) Check(costUSD float64, usage core.Usage) error {
	if b == nil {
		return nil
	}
	if b.MaxCostUSD > 0 && costUSD > b.MaxCostUSD {
		return &BudgetExceededError{
			Reason:   fmt.Sprintf("cost $%.6f > limit $%.6f", costUSD, b.MaxCostUSD),
			SpentUSD: costUSD,
			LimitUSD: b.MaxCostUSD,
		}
	}
	total := usage.TotalTokens
	if total == 0 {
		total = usage.InputTokens + usage.OutputTokens
	}
	if b.MaxTotalTokens > 0 && total > b.MaxTotalTokens {
		return &BudgetExceededError{
			Reason:     fmt.Sprintf("total tokens %d > limit %d", total, b.MaxTotalTokens),
			Tokens:     total,
			TokenLimit: b.MaxTotalTokens,
		}
	}
	if b.MaxInputTokens > 0 && usage.InputTokens > b.MaxInputTokens {
		return &BudgetExceededError{
			Reason:     fmt.Sprintf("input tokens %d > limit %d", usage.InputTokens, b.MaxInputTokens),
			Tokens:     usage.InputTokens,
			TokenLimit: b.MaxInputTokens,
		}
	}
	if b.MaxOutputTokens > 0 && usage.OutputTokens > b.MaxOutputTokens {
		return &BudgetExceededError{
			Reason:     fmt.Sprintf("output tokens %d > limit %d", usage.OutputTokens, b.MaxOutputTokens),
			Tokens:     usage.OutputTokens,
			TokenLimit: b.MaxOutputTokens,
		}
	}
	return nil
}

// MaxCost returns a StopCondition that gracefully halts a ToolLoopAgent once
// cumulative USD spend reaches or exceeds limitUSD.
func MaxCost(limitUSD float64) StopCondition {
	return func(steps []StepResult) bool {
		var total float64
		for _, s := range steps {
			total += s.CostUSD
		}
		return limitUSD > 0 && total >= limitUSD
	}
}

// MaxTokens returns a StopCondition that gracefully halts a ToolLoopAgent once
// cumulative tokens reach or exceed limit.
func MaxTokens(limit int) StopCondition {
	return func(steps []StepResult) bool {
		var total int
		for _, s := range steps {
			t := s.Usage.TotalTokens
			if t == 0 {
				t = s.Usage.InputTokens + s.Usage.OutputTokens
			}
			total += t
		}
		return limit > 0 && total >= limit
	}
}
