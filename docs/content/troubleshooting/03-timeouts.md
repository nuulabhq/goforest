# Find where a request timed out

Distinguish a policy timeout from a caller cancellation and check that downstream work really stops when the caller leaves.

## Draw the time budget

A client allows two seconds. The service spends 300 milliseconds waiting for a connection, then attempts a remote operation twice. Each attempt has a one-second limit and there is a delay between attempts. Even when each configured limit looks reasonable, the combined path cannot fit inside the client's deadline.

Choose an overall deadline based on how long the result remains useful. Deduct queueing, retry delays and the time needed to encode the response. Pass the caller's context to the policy, and pass the context supplied by **each attempt** to the downstream operation. Reusing the outer context inside the attempt loses the narrower timeout.

## Pass the attempt deadline into the HTTP call

This version wraps a read-only lookup. The client is shared, and every attempt builds a new request with the context it received from the policy. The caller supplies the overall deadline through `ctx`.

```go
package example

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/nuulabhq/goforest/resilience"
)

func ForecastStatus(ctx context.Context, client *http.Client, endpoint string) (int, error) {
	policy := resilience.NewPolicy(resilience.PolicyConfig{
		Name: "forecast", Timeout: 500 * time.Millisecond,
	})
	return resilience.Execute(ctx, policy, func(attempt context.Context) (int, error) {
		req, err := http.NewRequestWithContext(attempt, http.MethodGet, endpoint, nil)
		if err != nil {
			return 0, err
		}
		res, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return res.StatusCode, fmt.Errorf("forecast: %s", res.Status)
		}
		return res.StatusCode, nil
	})
}
```

Use a configured forecast URL. For a local experiment supply a test server that waits for `r.Context().Done()`. First give the caller two seconds, then 100 milliseconds. In the second run the caller’s deadline should arrive before the policy's 500 milliseconds.

```go
ctx, cancel := context.WithTimeout(c.Context(), 100*time.Millisecond)
defer cancel()
status, err := ForecastStatus(ctx, client, forecastURL)
```

If the service returns promptly but the upstream keeps running, look for an outbound call using `context.Background()` or the original parent in place of `attempt`. Also check the upstream handler itself for work that ignores cancellation.

## Observe both ends of the cancellation

Save `timeout_test.go` and run `go test -race -v timeout_test.go`. There is no remote dependency. A channel records when the operation itself notices cancellation. This separates “the policy returned” from “the work stopped.”

```go
package example_test

import (
    "context"
    "errors"
    "testing"
    "time"

    "github.com/nuulabhq/goforest/resilience"
)

func TestAttemptStops(t *testing.T) {
    policy := resilience.NewPolicy(resilience.PolicyConfig{
        Name: "forecast", Timeout: 30 * time.Millisecond,
    })
    stopped := make(chan struct{})
    _, err := resilience.Execute(t.Context(), policy, func(attempt context.Context) (string, error) {
        defer close(stopped)
        <-attempt.Done()
        return "", attempt.Err()
    })
    if !errors.Is(err, resilience.ErrTimeout) { t.Fatal("unexpected result", err) }
    select {
    case <-stopped:
        t.Log("forecast stopped")
    case <-time.After(time.Second):
        t.Fatal("operation continued after timeout")
    }
}
```

The test expects the policy error and an acknowledgement from the operation. A timeout does not forcibly terminate a goroutine. If the acknowledgement never arrives, look for a blocking call that does not observe context cancellation. Check the context supplied to `http.NewRequestWithContext`, database query methods or channel selects.

## Inspect the trace before adding retries

Compare the start of the incoming request with connection acquisition, the first downstream call and any retry spans. Use the same request ID in application logs. A long gap before the first call points to a queue or pool. Several short attempts followed by a deadline suggest accumulated backoff. An immediate rejection can mean a circuit is already open. See [retry conditions](/docs/reliability-standalone/retries).

A caller disconnect can invalidate the whole operation. Look at `ctx.Err()` on the outer request as well as the policy error. Keep the original wrapped error through the service layer so you can use `errors.Is` alongside the trace.

## Recover a write with an uncertain outcome

A reader can usually repeat a query. For a write, the remote operation may have succeeded before the response timed out. Look up its operation ID or receipt, then decide whether a retry is appropriate. Preserve [the idempotency key](/docs/reliability-standalone/idempotency) across attempts. If the intended work should continue beyond a disconnected browser, move it into a [queue](/docs/ai-workflows-mcp/queues) with an explicit lifetime and a result the client can look up later.
