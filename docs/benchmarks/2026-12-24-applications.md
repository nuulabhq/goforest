# Forest in larger Go applications

**Forest completed 6/6 tasks on the first submission.** Across the five frameworks, 30/30 submissions passed the behavior checks and 29/30 met every requirement. Agents had to add a feature and write regression tests in an existing app. They could run local tests and revise their own work before submitting once.

[Filter the results by model or application](2026-12-24-applications.html) · [Inspect every grade and source fingerprint](2026-12-24-applications.json) · [Earlier five-task comparison](2026-12-24-http-auth.md)

## How Forest compared

The median completed Forest session took **69.4 s**. Comparing each Forest session with the median of other successful submissions for the same model and service, Forest was quicker in **3 of 6** comparisons. The median relative time for Forest was **1.8% above** the peer median. Forest landed in the middle of the five overall medians, with no consistent speed advantage across matched trials. These are wall-clock coding times on one machine. Small differences are hard to distinguish from model and tool latency.

| Framework | Behavior | Complete | All times | Complete time | Coverage | Test lines |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Forest checkout | 6/6 | 6/6 | 69.4 s | 69.4 s | 86.5% | 140 |
| Gin | 6/6 | 6/6 | 65.6 s | 65.6 s | 86.7% | 149 |
| Fiber | 6/6 | 6/6 | 75.1 s | 75.1 s | 85.6% | 155.5 |
| Echo | 6/6 | 6/6 | 65.4 s | 65.4 s | 86.9% | 150.5 |
| Chi | 6/6 | 5/6 | 74.9 s | 77.5 s | 83.0% | 138 |

Times, coverage and lines are medians. “All times” includes incomplete work. “Complete time” uses only successful submissions. Coverage counts the percentage of Go statements exercised by the app's original tests and agent-written tests together, with the hidden suite excluded. Test lines count physical additions to Go test files, including spacing and imports. The adapters and test strategies vary, so read these as indicators of what the agent left behind.

## Results by model

The larger difference was between models. Terra submitted fastest, and its visible tests covered a median of 77.2% of statements. Astra and Sol completed all ten assignments each and finished within 0.1 percentage point of one another on median coverage. Astra took about 21 seconds less than Sol at the median. The models made their own choices about how much testing to do before submission.

| Model | Behavior | Complete | All times | Complete time | Coverage | Test lines |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| GPT-6.3 Astra | 10/10 | 10/10 | 70.3 s | 70.3 s | 89.5% | 155 |
| GPT-6.2 Sol | 10/10 | 10/10 | 90.9 s | 90.9 s | 89.6% | 171.5 |
| GPT-6.1 Terra | 10/10 | 9/10 | 40.2 s | 40.0 s | 77.2% | 39 |

| Model | App | Forest | Gin | Fiber | Echo | Chi | Peer median¹ |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| GPT-6.3 Astra | Returns | 65.2 s | 65.6 s | 92.5 s | 67.1 s | 77.5 s | 72.3 s |
| GPT-6.3 Astra | Support | 73.6 s | 65.6 s | 74.7 s | 64.5 s | 78.0 s | 70.2 s |
| GPT-6.2 Sol | Returns | 88.5 s | 95.1 s | 75.5 s | 66.3 s | 72.4 s | 73.9 s |
| GPT-6.2 Sol | Support | 86.4 s | 101.0 s | 103.2 s | 100.0 s | 93.4 s | 100.5 s |
| GPT-6.1 Terra | Returns | 42.0 s | 39.9 s | 35.6 s | 40.0 s | 44.4 s | 40.0 s |
| GPT-6.1 Terra | Support | 39.9 s | 39.2 s | 40.4 s | 61.5 s | 48.3 s † | 40.4 s |

¹ The last column is the median for completed submissions on the other frameworks with that same model and app. A dagger (†) marks an incomplete submission. All individual times are shown, including incomplete work. The calculations use the unrounded measurements.

### Incomplete work

The only incomplete submission passed every behavior check but omitted the requested regression test. That was an agent omission on a Chi project. The evidence gives no reason to attribute it to the router.

- Trial 06 · GPT-6.1 Terra · Chi · Support — No added test

## Priorities for Forest

1. Make first-request initialization safe under concurrency. The support control found a real framework race even with correct ticket logic.
2. Check for a matching regression test when reviewing an agent change. The missing test occurred on a peer framework. Forest could flag similar omissions in its agent workflow and report coverage alongside a successful test run.
3. Test framework-specific work next. Give agents an existing service that needs authorization middleware, dependency injection and route changes without a prepared adapter. This run provides a baseline for comparing those tasks with and without Forest's CLI and MCP tools.

## What the agents changed

The projects were purpose-built benchmark services with real framework routers, in-process HTTP requests, shared Go business logic and existing regression suites. Each agent received the service's README, working starter and an empty route registration function. The same domain code and hidden checks ran on every framework.

- **Returns** started with 663–669 Go lines across four packages, including tests. Agents added a manager-only partial refund operation to a seven-route SQLite app. Seven hidden groups checked original purchase prices, store boundaries, validation, order state, receipts after reopening SQLite, rollback after injected failures and eight simultaneous retries. The app provided a schema, a transaction helper and a single-connection database pool.
- **Support** started with 760–766 Go lines across five packages, including tests. Agents implemented one-time ticket escalation in a six-route in-memory service with versioned updates. Eight hidden groups checked event history, workspace permissions, filtering, queue counters, strict input, conflict rules and concurrent requests. Twenty-four simultaneous escalations had to produce exactly one committed event.

**Additional stress checks** passed in 30/30 submissions. These checks were added after grading began and carry no points. Sixteen independent refund requests competed for two items. Only two could succeed, and the order had to remain correct after reopening SQLite. The support test ran 20 rounds of 24 simultaneous assignments, closures and escalations per submission. Each round required one winner and consistent ticket history. All ten reference apps passed these checks.

### A test harness correction

During trial 19, two unexported constants in the agent's tests (`cart` and `mug`) collided with names in the hidden tests. We renamed the returns suite's private identifiers, verified that no assertions or request data changed and ran the corrected tests on every returns submission. The app code and recorded times stayed the same. The archive retains the original build failure. Agents received no feedback or second attempt.

## A Forest initialization race

The first support reference exposed a race when concurrent requests entered [`App.ServeHTTP`](../../app.go#L580) on a fresh Forest instance. The race detector reported concurrent route compilation in [`App.Init`](../../app.go#L384). Replaying the original setup reproduced it. Before any timed run, the Forest starters were changed to call `app.Init(context.Background())` after registration and before serving requests. This is an application-level workaround. The underlying checkout is unchanged. The reported scores describe explicitly initialized Forest. The replay archive preserves the original trace and both setups.

## How to interpret the run

- Each model × framework × service combination had one independent session. We selected three models in the native Codex agent runner with fresh context, no explicit reasoning override, no cross-agent feedback and no human corrections. All three belong to one model family. There were up to three concurrent sessions. Command timing ran from the first shell invocation through submission, with an eight-minute limit. Build caches were prewarmed and isolated. Agent shells had no network access.
- The behavioral check required the original tests, submitted tests and all hidden groups to pass with `go test -race -count=1`. A full pass also required an added, executed regression test, unmodified protected files and the time limit. Every starter passed its own tests, every blank failed all of its hidden groups and all ten reference implementations passed.
- We used Go 1.27.5 on macOS arm64, the same local Forest source as the prior HTTP rerun, Gin v1.12.0, Fiber v3.8.0, Echo v5.5.0 and Chi v5.5.0. The Forest module points at the local source snapshot through a Go workspace. SQLite used modernc.org/sqlite v1.64.0.
- This comparison measures feature work on two existing services. Most changes were shared Go logic. The supplied adapters handled request parameters and conversion to standard Go handlers. It gives limited evidence about framework-specific APIs, building a whole production app, deployment, runtime throughput or how Forest CLI and MCP assistance change the result. A single run per combination cannot establish a reliable speed ranking.

The local `forest-application-trials-2026-12-24.zip` bundle contains all starters, prompts, submissions, coverage profiles, hidden tests, reference code, sanitized logs, Forest source and a Python replay program. See the included README for verification and replay commands. The source tree fingerprints in the JSON use SHA-256 over the sorted file checksum list.
