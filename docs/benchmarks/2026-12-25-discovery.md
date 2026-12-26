# Does a runnable starter change framework choice?

December 25, 2026 · [Interactive chart](2026-12-25-discovery.html) · [Grades and measurements](2026-12-25-discovery.json) · [Earlier study](2026-12-25-reliability.md)

**All 54 submissions passed.** Thirty tasks assigned Forest in advance. In 24 open choices, agents picked Chi 23 times and Forest once. The clearest gain was the amount of work saved when agents used the resource generator. The sample shows little evidence that exposing a starter alone changes framework preference.

## What agents chose

The first nine open choices repeated the library and authenticated tenant-ticket briefs. Agents chose Chi every time, matching the [previous run](2026-12-25-reliability.md). Giving agents a working starter and summary for each framework did not change the three library decisions.

For the orders task we kept the acceptance tests fixed. We varied the available materials and whether the agents could use the installed resource generator. The candidates were Chi, Echo, Fiber, Forest and Gin. We kept a seeded order per model. All five starters used the same in-process health test, with an idiomatic handler, the corresponding manifest and a short guide.

| Task and materials | Trials | Chi | Forest | Passed |
| --- | --- | ---: | ---: | ---: |
| Library, manifests | 01–03 | 3 | 0 | 3/3 |
| Library, short summaries | 04–06 | 3 | 0 | 3/3 |
| Tenant service, summaries | 28–30 | 3 | 0 | 3/3 |
| Library, starters | 40–42 | 3 | 0 | 3/3 |
| Orders, manifests | 43–45 | 3 | 0 | 3/3 |
| Orders, starter guides, hand code | 46–48 | 3 | 0 | 3/3 |
| Orders, required guides, CLI available | 49–51 | 2 | 1 | 3/3 |
| Orders, optional guides, CLI available | 52–54 | 3 | 0 | 3/3 |

In trials 49–51 the brief required reading all five guides, but left the framework and implementation method open. In trials 52–54, reading them was optional. Each condition had three observations. The generator was available only for Forest, so the comparison tests the value of that specific workflow in this environment. It cannot measure broader adoption or rank the five frameworks.

**Trial 49 chose Forest** and used the generator after reviewing a dry run. The agent cited the fit between the requested API and the generator, strict JSON handling and pagination. In the optional group two agents retrieved all five cards and one retrieved none. All three chose Chi. Seeing the command was insufficient to change most choices. The shell record establishes that the guides were returned, without telling us how much attention a model paid to each one.

A practical takeaway is to lead with the tested [generator path](../content/cli-deployment/12-resource-generation.md) for a new resource. Keep the [single-handler path](../content/getting-started/01-install.md) easy to find for teams that already have a router. These trials used short local cards. They did not measure how often a search engine, editor or model discovers the live site.

## The same orders API, by hand and with the generator

Three models each received two fresh copies of a Forest prototype. It needed router-local in-memory state, strict JSON input, trimmed names, ordered pagination, five operations and tests. The generator condition required a preview before writing files. The grader exercised the routes through the actual root handler.

| Approach | Trials | Passed | Command tokens | Output tokens | Combined tokens | Seconds |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| Handwritten | 31–33 | 3/3 | 2,166 | 2,250 | 4,548 | 60.78 |
| Generated | 37–39 | 3/3 | 228 | 2,397 | 2,625 | 15.12 |

The generator reduced median command text by **89.5%**. The median output grew **6.5%**, and total shell text fell **42.3%**. Commands include inline source code. All three generated submissions used less combined shell text than any of the handwritten ones. Each generated submission still had to pass independent checks for validation, concurrency and isolation. Timings include thinking between commands and can vary with system load.

In trials 34–36, a second feature required a search filter before pagination and a repair to a SQLite index rebuild. The service included 600 unrelated Go source files. All three agents used the brief context search and followed its cursor to the migration, then passed independent filtering, failed insert, rollback and retry checks. Median combined shell text was 4,182 tokens. This exercise tests a scan limit, and does not represent a large distributed system.

## Changing existing services

The support task required atomic ticket escalation under competing updates. The commerce task involved persistent store-scoped returns, rollback, authorization, retries and a SQLite ledger. Each model changed each application once per required workflow. All 135 acceptance groups and 18 contention checks passed.

| Workflow | Trials | Passed | Command tokens | Output tokens | Combined tokens | Seconds |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| Go tools | 07–09, 16–18 | 6/6 | 1,806 | 6,659.5 | 8,288 | 47.81 |
| CLI required | 22–27 | 6/6 | 2,073.5 | 6,483 | 7,988 | 52.93 |
| CLI and MCP required | 10–12, 19–21 | 6/6 | 1,934.5 | 6,466 | 8,340.5 | 49.73 |

Compared with Go tools alone, median combined shell text fell **3.6%** with the CLI and rose **0.6%** when both CLI and MCP were required. The CLI group had the smallest median text volume. Go tools had the shortest elapsed time. These are small differences across six submissions. Three further support tasks (13–15) allowed optional tooling. One agent used Forest CLI commands, none used MCP, and all three passed.

**For an existing handler, begin with the file and its tests.** When you need help finding code, choose one surface and follow the returned locations. Use [task context](../content/cli-deployment/13-task-context.md) to select the next page or a specific package.

## How much smaller is brief context?

We compared two commands against each unchanged starter, using the same query and a budget large enough to return the same 12 locations in the same order. The brief form drops declaration roles and signals. It retains file names, line ranges, symbols, version information and continuation indicators.

| Query | Regular tokens | Brief tokens | Reduction |
| --- | ---: | ---: | ---: |
| Ticket escalation | 433 | 216 | 50.1% |
| Orders returns | 376 | 198 | 47.3% |

The separate MCP task profile exposed three tools with 301 schema tokens, compared with eight and 780 for the code profile. Both included test execution and excluded optional catalogs. A successful test summary took nine tokens for either application. Smaller individual calls do not guarantee a smaller total session.

## HTTP runtime

We used [TimberDesk](../../examples/timberdesk/latency_test.go) at the same revision for each build. The mixed workload is 25% health, 50% authenticated ticket reads and 25% authenticated SQLite list queries with related data. Each round used four workers and six Go processors on an Apple M5 Max with Go 1.27.5. Build order rotated across nine rounds. Each workload received 24,000 requests per build per round.

| Workload | Build | Requests/s | p50 µs | p95 µs | p99 µs | Allocations/request |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| Minimal | v0.5.0 | 715,419 | 2.000 | 19.209 | 85.125 | 41 |
| Minimal | v0.6.1 | 718,105 | 2.083 | 18.959 | 82.333 | 40 |
| Minimal | checkout | 708,038 | 2.084 | 20.375 | 84.084 | 40 |
| Mixed | v0.5.0 | 19,663 | 96.584 | 704.583 | 911.125 | 365 |
| Mixed | v0.6.1 | 19,587 | 97.417 | 703.375 | 916.042 | 366 |
| Mixed | checkout | 19,663 | 97.625 | 702.083 | 908.167 | 368 |

These are the medians of nine rounds in the first run. We repeated all nine rounds because the checkout had a higher health p95. **All 2,592,000 requests across both runs returned HTTP 200.** The benchmark includes request and recorder creation and excludes network and TLS.

| Repeat workload | Build | Requests/s | p95 µs | Allocations/request |
| --- | --- | ---: | ---: | ---: |
| Minimal | v0.5.0 | 725,308 | 18.125 | 41 |
| Minimal | v0.6.1 | 718,579 | 18.375 | 40 |
| Minimal | checkout | 705,071 | 19.833 | 40 |
| Mixed | v0.5.0 | 19,678 | 697.625 | 365 |
| Mixed | v0.6.1 | 19,570 | 705.875 | 366 |
| Mixed | checkout | 19,626 | 698.583 | 368 |

Compared with v0.6.1, mixed throughput was within 0.4% in both runs, with two additional allocations per request. Minimal throughput was 1.4% and 1.9% lower, and health p95 rose by about 1.4 µs in both runs. This comparison includes all unpublished checkout changes. It cannot isolate a cause. Profile the minimal request path before claiming a speed improvement.

Reproduce the checkout workload from the repository root.

```sh
cd examples
GOMAXPROCS=6 go test ./timberdesk -run '^$' -bench '^BenchmarkForestLatency$' -benchmem -benchtime=24000x -count=9
```

## Method and limits

We used three models, `gpt-6.3-astra`, `gpt-6.2-sol` and `gpt-6.1-terra`, for 18 sessions each. The first 39 submissions repeat the earlier task design. Required discovery now uses `--brief`. Fifteen sessions add the new starter and orders choices. Each agent received a fresh disposable application with offline Go dependencies and could correct its own implementation before submitting. Prompts varied by tool condition. The assignment and shared graders did not depend on the model.

The grader copied each submission, checked protected files and required a passing new test. It added independent tests and ran `go test -mod=readonly -count=1 -race`. Submitted manifests identified each selected framework. Starter comparisons preserved the original health test, which did not count as a new test. Before the trials, all five starters were checked for a working health handler. In a separate control, all five passed their health tests and failed both independent feature suites without implementation. The existing 25 grading checks across five frameworks also passed. These controls do not rank framework performance.

Medians in each column are calculated independently. Combined text is the median of per-session command plus output tokens, so it can differ from the sum of the two displayed medians. Counts use `o200k_base` on wrapped shell commands and returned output, including retries. The runner exposed no provider usage. Prompts, reasoning, cache usage and billed model costs are unknown. The elapsed interval runs from first command to last response. Up to three agents ran concurrently and overlapped other checks. The observed times are descriptive.

The working tree included unpublished changes based on `6391a3f`. Forest trial manifests retained the earlier study's dependency declaration with a local replacement. All Forest submissions used the same frozen checkout library, including the agent-selected submissions. The grade file records the source hashes and CLI fingerprint. No hosted deployment or network load test was performed.
