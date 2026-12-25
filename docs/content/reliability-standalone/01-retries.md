# Retries and timeouts

Bound an outbound call, retry only the failures your dependency can recover from and prevent a slow service from exhausting concurrent requests.

## Assign a budget to the whole call

A trail page needs a conditions report. A busy service might recover after a brief delay. An unknown station will stay unknown no matter how often you request it. Decide which errors justify another attempt, how much time one attempt can take and when the page needs to move on.

[resilience.NewPolicy](/reference/resilience#NewPolicy) accepts a timeout per attempt. Supply a context deadline to [Execute](/reference/resilience#Execute) for the overall request. A policy with a 150 ms timeout, three attempts and delays of 50 ms and 100 ms can spend 600 ms on attempts and waits alone. Allow for client work and scheduling. If the page must respond within 400 ms, shorten the policy or stop early and return a clearly labeled older report.

## Protect a weather lookup

Give each dependency its own long-lived policy. The following service wraps the [HTTP client](/docs/http-controllers/http-client) in a resilience policy. The underlying client uses zero retries so there is a single attempt budget. The policy retries a busy server but lets validation and missing-record errors reach the caller immediately.

```go
package example

import (
	"context"
	"errors"
	"time"

	"github.com/nuulabhq/goforest/httpclient"
	"github.com/nuulabhq/goforest/resilience"
)

type Report struct {
	Closed bool `json:"closed"`
}
type Conditions struct {
	client *httpclient.Client
	policy *resilience.Policy
}

func NewConditions(baseURL string) *Conditions {
	client := httpclient.New(httpclient.Config{BaseURL: baseURL})
	policy := resilience.NewPolicy(resilience.PolicyConfig{
		Name: "conditions", Timeout: 150 * time.Millisecond,
		Retry: &resilience.RetryConfig{
			MaxAttempts: 3, BaseDelay: 50 * time.Millisecond,
			RetryIf: func(err error) bool {
				var status *httpclient.StatusError
				return errors.As(err, &status) && status.Status == 503
			},
		},
		Bulkhead: &resilience.BulkheadConfig{MaxConcurrent: 20},
	})
	return &Conditions{client, policy}
}

func (c *Conditions) Read(ctx context.Context, station string) (Report, error) {
	ctx, cancel := context.WithTimeout(ctx, 700*time.Millisecond)
	defer cancel()
	return resilience.Execute(ctx, c.policy, func(attempt context.Context) (Report, error) {
		res, err := httpclient.Get[Report](attempt, c.client, "/conditions",
			httpclient.WithQuery("station", station))
		if err != nil {
			return Report{}, err
		}
		return res.Data, nil
	})
}
```

Create `NewConditions` once when constructing the service and pass the request context to `Read`. A sequence of `503`, `503`, `200` returns the last report. A `404` ends after a single request. The policy above deliberately excludes timeouts and other failures until you decide which are recoverable.

Handle the result explicitly when building an HTTP response. The zero value of `Closed` is false and could be mistaken for confirmation that a trail is open.

```go
report, err := conditions.Read(c.Context(), c.Param("station"))
if err != nil {
	return forest.ServiceUnavailable("current conditions unavailable")
}
return c.OK(report)
```

For a dependency that routinely stays down for several minutes, configure a circuit breaker on the same policy. Monitor rejected calls separately from upstream errors to distinguish an open circuit from a failed attempt.

## Set the backoff

| [RetryConfig](/reference/resilience#RetryConfig) field | Default when retry is enabled | Consequence |
| --- | --- | --- |
| `MaxAttempts` | 3 | Includes the first call. Use 1 for a single attempt. |
| `BaseDelay` | 100 ms | The first retry waits this long before jitter. |
| `Multiplier` | 2 | The next delay doubles. |
| `MaxDelay` | 5 seconds | Caps each delay before jitter. |
| `Jitter` | false | Enabling it spreads waits over roughly half to all of the calculated delay. |

Leave `Retry` nil to omit retry behavior entirely. A nonpositive `MaxAttempts` inside a supplied config selects the default. Forest stops on `context.Canceled`, `ErrCircuitOpen` and `ErrBulkheadFull` before consulting the predicate. Supply `RetryIf` to explicitly classify the errors your dependency produces. For instance, the test excludes `resilience.ErrTimeout`. Include it only if another attempt is safe.

## Keep concurrent work bounded

Pass the attempt context to your database driver or HTTP client. With a positive timeout Forest can return while the operation is still running. Code that ignores cancellation can overlap the next attempt. For writes, use [an idempotency key](/docs/reliability-standalone/idempotency) and a database constraint where the update is committed.

The policy acquires a bulkhead slot around the whole operation, including retry delays. Circuit-breaker admission happens for each attempt. Reuse the policy instance to share that state across requests to one dependency. With a positive `MaxHedges`, Forest runs the hedged attempts and skips the retry loop. Avoid multiplying attempts in a second layer such as a client library.

[ExecuteWithFallback](/reference/resilience#ExecuteWithFallback) passes the failure and the original context to your fallback. Check that context before starting more work. Record the failure separately when serving a cached report so visitors can distinguish an old reading from a current one.

## Check behavior under failure

Run the repository tests for retry classification, timeouts, circuit transitions and admission. Compare the attempts in the [resilience playground](/playground?tab=resilience) with your [request metrics](/docs/observability-benchmarks/metrics). A successful request may have required several dependency calls.

```bash
go test -count=1 -v ./resilience -run '^Test(RetryTimeoutAndFallback|CircuitBreakerTransitionsAndBulkheadAndHedge|ResilienceHTTPInterceptorAndModulePresets)$'
```

## Check attempts without relying on elapsed time

Save this as `conditions_test.go` in a package using Forest. Run `go test -run '^TestConditionsRetry$' -v`. We inspect the delays sent to `OnRetry` so a slow test runner can still verify the intended policy. The operation does its work locally.

```go
package example_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/resilience"
)

func TestConditionsRetry(t *testing.T) {
	busy := errors.New("station busy")
	missing := errors.New("unknown station")
	var delays []time.Duration
	policy := resilience.NewPolicy(resilience.PolicyConfig{
		Name:    "conditions",
		Timeout: time.Second,
		Retry: &resilience.RetryConfig{
			MaxAttempts: 3,
			BaseDelay:   time.Millisecond,
			RetryIf:     func(err error) bool { return errors.Is(err, busy) },
			OnRetry: func(_ int, _ error, delay time.Duration) {
				delays = append(delays, delay)
			},
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	calls := 0
	report, err := resilience.Execute(ctx, policy, func(ctx context.Context) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		calls++
		if calls < 3 {
			return "", fmt.Errorf("cedar: %w", busy)
		}
		return "clear", nil
	})
	want := []time.Duration{time.Millisecond, 2 * time.Millisecond}
	if err != nil || report != "clear" || calls != 3 || !slices.Equal(delays, want) {
		t.Fatalf("report=%q err=%v calls=%d delays=%v", report, err, calls, delays)
	}

	calls = 0
	_, err = resilience.Execute(ctx, policy, func(context.Context) (string, error) {
		calls++
		return "", missing
	})
	if !errors.Is(err, missing) || calls != 1 || len(delays) != 2 {
		t.Fatalf("unexpected retry of missing station, err=%v calls=%d", err, calls)
	}
}
```

The success path makes three calls after two waits. Wrapping the busy error with the station name preserves the match through `errors.Is`. The second path adds no wait. Change `MaxAttempts` to two and the first assertion should report the final busy error. That is a useful way to verify what a caller will receive when retries run out.
