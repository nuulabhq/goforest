export function pricingProgram(input: number, cached: number, output: number, cap: number) {
  return `package main

import (
    "fmt"
    "github.com/nuulabhq/goforest/ai"
    "github.com/nuulabhq/goforest/core"
)

func main() {
    prices := ai.Pricing{InputPerMillion: 1.25, CachedInputPerMillion: 0.31, OutputPerMillion: 5}
    usage := core.Usage{InputTokens: ${input}, CacheReadTokens: ${cached}, OutputTokens: ${output}}
    budget := ai.Budget{MaxCostUSD: ${cap}}
    cost := prices.Calculate(usage)
    fmt.Printf("Cost $%.5f · allowed %t\\n", cost, budget.Check(cost, usage) == nil)
}
`
}

export function breakerProgram(threshold: number, retry: boolean, fallback: boolean) {
  return `package main

import (
    "context"
    "errors"
    "fmt"
    "github.com/nuulabhq/goforest/resilience"
)

func main() {
    policy := resilience.NewPolicy(resilience.PolicyConfig{
        CircuitBreaker: &resilience.CircuitBreakerConfig{FailureThreshold: ${threshold}},
        Retry: &resilience.RetryConfig{MaxAttempts: ${retry ? 2 : 1}},
    })
    upstream := func(context.Context) (string, error) {
        return "", errors.New("upstream unavailable")
    }
    for i := 1; i <= ${threshold + 1}; i++ {
        value, err := resilience.${fallback ? `ExecuteWithFallback(context.Background(), policy, upstream,
            func(context.Context, error) (string, error) { return "cached", nil })` : 'Execute(context.Background(), policy, upstream)'}
        fmt.Println(i, policy.CircuitBreaker.State(), value, err)
    }
}
`
}
