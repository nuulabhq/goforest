# Test asynchronous scenarios

Follow an accepted import to completion, decide which observations should be retried and export named steps for your CI runner.

## Separate acceptance from completion

A successful submission only proves the server accepted a request. A worker may still be waiting for capacity, retrying a downstream call or committing a result. A test that sleeps for a guessed duration can miss a regression on a fast machine and fail intermittently on a slow one.

Give the worker a channel it must wait on before it publishes its result. The test controls exactly when that channel opens. Before releasing it, verify that a caller sees a pending job. After releasing it, keep asking for the state until the worker reports success or a deadline expires.

## Follow a job through the public API

Use a helper that accepts a configured suite and a path from the submission receipt. When the API returns `204` while work is pending, keep checking until the endpoint returns `200` and a complete state. Treat any other status as a failure that deserves immediate attention. Returning the error to a scenario step preserves its name in test output.

```go
package example

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nuulabhq/goforest/e2e"
)

func WaitForImport(ctx context.Context, api *e2e.Suite, path string) error {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		res, err := api.Get(path).DoErr()
		if err != nil {
			return err
		}
		switch res.Status {
		case 200:
			var result struct {
				State string `json:"state"`
			}
			if err := json.Unmarshal(res.Body, &result); err != nil {
				return err
			}
			if result.State != "complete" {
				return fmt.Errorf("unexpected import state %q", result.State)
			}
			return nil
		case 204:
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-tick.C:
			}
		default:
			return fmt.Errorf("import returned HTTP %d", res.Status)
		}
	}
}
```

Run the helper in a scenario when the application supplies its own worker. Use a fresh import ID provided by your fixture. The following fragment assumes that `api` already has a bounded HTTP timeout, and `path` belongs to this run.

```go
report := e2e.NewScenario(t, "import a trail").
	Step("submit", func() error {
		res, err := api.Post(path).DoErr()
		if err != nil { return err }
		if res.Status != 202 { return fmt.Errorf("submission returned HTTP %d", res.Status) }
		return nil
	}).
	Step("complete", func() error {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		return WaitForImport(ctx, api, path)
	}).Run()
```

The deadline stops polling between requests. It cannot interrupt the `DoErr` call itself, so set the suite's HTTP timeout below the polling budget. The worker can finish immediately, in which case the first poll sees `200`. To test the intermediate pending state deterministically, control when the worker can start as in the final example.

## Choose the right assertion

[Consistently](/reference/e2e#Consistently) should succeed on every observation during the interval. It fails on the first error. Polling samples a system and cannot prove that a very short transition never occurred. The explicit worker gate in the verification example provides the ordering guarantee.

[Eventually](/reference/e2e#Eventually) checks immediately and returns on the first success. A nonpositive timeout selects five seconds and a nonpositive interval selects 20 milliseconds. On timeout it reports the last condition error. Use `DoErr` inside the callback so an unsuccessful observation can be retried. A fatal assertion inside that callback would end the test immediately.

The timeout bounds polling between attempts. It cannot interrupt a condition that blocks indefinitely. Use an HTTP client timeout and pass a bounded context to any database or queue calls. Here the request timeout is shorter than the polling budget.

## Interpret reports and cleanup

[Scenario.Run](/reference/e2e#Scenario.Run) executes steps in order. Registered `Defer` callbacks run in reverse order as `Run` exits. Use them for resources needed only during the scenario. Use `t.Cleanup` for resources the later polling steps still need.

A report covers the steps inside its scenario. The JSON contains per-step durations and the XML contains one test case per step. The complete example below writes to a temporary directory which Go removes after the test. Use an existing CI artifact directory with unique filenames per run to retain successful reports.

A failed step calls `t.Fatalf`, so code following `Run` cannot export a failed report. Retain the test runner's own output as well. Run `go test -json -count=1 import_test.go > results.jsonl` and preserve the command's exit status. Try changing the expected submission status to 201 to see the failing step name and observed status.

Finally, replace the simulated worker with a [queue worker](/docs/ai-workflows-mcp/workers) and query its public result. Include the job ID in errors so a failed check can be matched to the worker's logs.

## Run a controlled import

Save as `import_test.go`. Run `go test -race -count=5 -v import_test.go` on a toolchain supporting Go's race detector. The worker uses an atomic flag so the HTTP handler and background goroutine can safely observe a shared result.

```go
package example_test

import (
	"fmt"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
)

func TestImport(t *testing.T) {
	ctx := t.Context()
	release := make(chan struct{})
	var started, complete atomic.Bool
	app := forest.New(nil)
	const path = "/imports/ash"
	app.Router().POST(path, func(c *forest.Ctx) error {
		if started.CompareAndSwap(false, true) {
			go func() {
				select {
				case <-release:
					complete.Store(true)
				case <-ctx.Done():
				}
			}()
		}
		return c.JSON(http.StatusAccepted, map[string]string{"id": "ash"})
	})
	app.Router().GET(path, func(c *forest.Ctx) error {
		if !started.Load() {
			return forest.NotFound("unknown import")
		}
		if !complete.Load() {
			return c.NoContent()
		}
		return c.OK(map[string]string{"state": "complete"})
	})
	api := e2e.Start(t, app, e2e.WithTimeout(time.Second))
	expect := func(req *e2e.Request, want int) error {
		res, err := req.DoErr()
		if err != nil {
			return err
		}
		if res.Status != want {
			return fmt.Errorf("expected %d, got %d: %s", want, res.Status, res.Body)
		}
		return nil
	}

	report := e2e.NewScenario(t, "accept import").
		Step("missing before submission", func() error {
			return expect(api.Get(path), 404)
		}).
		Step("accept job", func() error {
			return expect(api.Post(path), 202)
		}).
		Step("pending until released", func() error {
			return expect(api.Get(path), 204)
		}).Run()

	dir := t.TempDir()
	if err := report.WriteJSON(filepath.Join(dir, "accept.json")); err != nil {
		t.Fatal(err)
	}
	if err := report.WriteJUnitXML(filepath.Join(dir, "accept.xml")); err != nil {
		t.Fatal(err)
	}

	e2e.Consistently(t, 50*time.Millisecond, 10*time.Millisecond, func() error {
		return expect(api.Get(path), 204)
	})
	close(release)
	e2e.Eventually(t, 2*time.Second, 10*time.Millisecond, func() error {
		return expect(api.Get(path), 200)
	})
	api.Get(path).Do().ExpectOK().ExpectJSONPath("$.state", "complete")
}
```

The three named steps check 404, 202 and 204 in order. This application defines 204 as its pending response. Your API may instead return 200 with a state field. In that case decode `res.Body` inside the condition and return an error that includes the last observed state.
