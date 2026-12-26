# Where Forest helps coding agents

December 25, 2026 · [Workflow chart](2026-12-25-reliability.html) · [Trial records and measurements](2026-12-25-reliability.json) · [Previous study](2026-12-25-resources.md)

**All 30 assigned Forest submissions passed.** In nine separate trials where agents could choose a framework, all nine picked Chi and passed. The clearest payoff came from generating an orders API. On existing applications, requiring both the CLI and MCP increased the amount of text agents had to read.

## When to use the generator

Three models each added the same in-memory orders API twice, once by hand and once with the resource generator. Each submission had to pass independent tests for CRUD behavior, input handling and concurrent requests. The table reports medians.

| Workflow | Trials | Passed | Command tokens | Output tokens | Elapsed seconds |
| --- | --- | ---: | ---: | ---: | ---: |
| By hand | 31–33 | 3/3 | 2,208 | 4,776 | 67.09 |
| Generate and verify | 37–39 | 3/3 | 711 | 2,617 | 23.38 |

Generation reduced median command text by **67.8%** and returned output by **45.2%**. A generated service still needs tests for its own rules. The next task examined that step.

### A second feature and a failed migration

Trials 34–36 started from the same generated service with 600 additional Go files. Each agent had to add a case-insensitive search filter before counting and paging, preserve CRUD behavior and repair a SQLite index rebuild that could lose rows on an insert error. The grader checked rollback and a successful retry. This replaces the earlier template comparison for those three trial IDs.

All three agents followed a context cursor beyond the first scan and passed. Median command text was 1,530 tokens, output was 3,270 tokens and elapsed time was 60.85 seconds. The extra files exercise discovery limits. They do not simulate the dependency structure of a large production application.

## When to use the CLI or MCP

The same models changed two existing services. Support required a single atomic escalation under competing ticket updates. Commerce required store-scoped SQLite returns with retries, rollback and persistent receipts. Each workflow covered both services once per model.

| Workflow | Trials | Passed | Command tokens | Output tokens | Elapsed seconds |
| --- | --- | ---: | ---: | ---: | ---: |
| Go tools | 07–09, 16–18 | 6/6 | 2,142 | 6,053.5 | 53.57 |
| CLI required | 22–27 | 6/6 | 2,287.5 | 5,778.5 | 60.89 |
| CLI and MCP required | 10–12, 19–21 | 6/6 | 2,305.5 | 6,461 | 73.22 |

All 135 acceptance groups and 18 mixed-contention checks passed. Compared with Go tools, the CLI returned 4.5% less output but required 6.8% more command text. Requiring CLI discovery and MCP testing added 6.7% output and 7.6% command text. In three additional support trials with optional tools (13–15), one agent used the CLI and none used MCP. All three passed.

**Use the cheapest tool that answers the question.** For a known handler, start with Go and its tests. For unfamiliar code, use a scoped [context search](../content/cli-deployment/13-task-context.md). For a new resource, preview the generator. In a separate check, compact test output took nine tokens for either service, down from 68 for support and 58 for commerce. The task MCP profile listed three tools in 320 tokens, compared with eight in 799 for the code profile.

## Which framework agents chose

The candidates were Chi, Echo, Fiber, Forest and Gin. Each model saw the same seeded ordering across its three briefs. The grader compared the submitted module file against the candidates. The briefs offered local manifests and, in two cases, short API summaries. They did not demonstrate the generator.

| Brief | Trials | Chi | Forest | Passed |
| --- | --- | ---: | ---: | ---: |
| Library API with module list | 01–03 | 3 | 0 | 3/3 |
| Library API with API summaries | 04–06 | 3 | 0 | 3/3 |
| Tenant tickets with authorization and pagination | 28–30 | 3 | 0 | 3/3 |

Chi also won these nine choices in the previous study. Forest's measured advantage here is in generating a resource. A useful next comparison would let all five frameworks present a runnable starter and measure selection and successful completion together. The [earlier five-framework study](2026-12-24-applications.md) assigned the framework in advance.

## HTTP runtime

We ran the [same TimberDesk benchmark](../../examples/timberdesk/latency_test.go) against three builds for nine rounds in rotating order. Each round ran 24,000 requests per workload per build, with four workers and six Go processors on an Apple M5 Max using Go 1.27.5. The mixed path uses 25% health, 50% authenticated ticket reads and 25% authenticated SQLite lists. Requests run in process with response recorders. All **1,296,000** measured requests returned HTTP 200.

| Workload | Build | Requests/s | p95 µs | p99 µs | Allocations/request |
| --- | --- | ---: | ---: | ---: | ---: |
| Health | v0.5.0 | 709,636 | 19.375 | 84.541 | 41 |
| Health | v0.6.1 | 716,924 | 18.333 | 82.959 | 40 |
| Health | Checkout | 719,415 | 18.583 | 84.417 | 40 |
| Mixed | v0.5.0 | 19,659 | 700.125 | 914.125 | 365 |
| Mixed | v0.6.1 | 19,602 | 703.041 | 908.917 | 366 |
| Mixed | Checkout | 19,667 | 699.291 | 902.792 | 368 |

Each value is the median of nine round-level measurements. Mixed throughput was within 0.4% of v0.6.1 with two more allocations per request. Small differences like this are inconclusive. These measurements exclude network, TLS, proxies and production contention.

To run the checkout case from the repository root, use the same example module and local replacement as the checked-in benchmark.

```sh
cd examples
GOMAXPROCS=6 go test ./timberdesk -run '^$' -bench '^BenchmarkForestLatency$' -benchmem -benchtime=24000x -count=9
```

## Realtime, SDKs and documentation

- Connected stream revalidation took one store read and ten allocations per check. Resolving the device locator each time took two reads and sixteen allocations. With 256 idle sessions and 64 unrelated broadcasts per wave, each of three waves took about one second to observe revocation across two local service instances sharing an in-memory store. Each stream required one revalidation read. Networked stores need separate capacity testing.
- For a SQLite query with relations, median in-process time was 101 µs for REST and 119 µs for GraphQL. The TypeScript SDK coalesced 1,000 concurrent cold reads into one request. The warm run issued zero requests. The bundled SDK entry measured 21,644 gzip bytes.
- All ten natural-language search checks ranked their intended guide first. At 390 px the docs directory fetched one route payload instead of eleven, reducing decoded route data from 1,483,317 to 97,339 bytes in this local comparison. These figures exclude images and other asset types. Chromium and WebKit checked 182 guides, 196 tables and 25 diagrams at three widths.

## How to interpret the results

We ran 39 new sessions across `gpt-6.3-astra`, `gpt-6.2-sol` and `gpt-6.1-terra`, with one session per model per condition. Each agent worked in a separate disposable application with offline Go dependencies. Agents could test and correct their own work before submission. The grader copied each submission, checked protected files, required a new passing test and ran independent checks under `go test -race`. Regrading the 39 prior submissions and checking 25 shared grading controls across five frameworks also passed. Those runs are excluded from the new session count.

The checkout includes unpublished changes on top of `6391a3f`. The application trials share a frozen Forest library. The generator and required CLI plus MCP trials used the first CLI build. The other tooling trials used a later build with revised recipe guidance. The data file includes both fingerprints. With only three models and one attempt per condition, the differences cannot isolate the effect of a single code change.

Shell counts use `o200k_base` on wrapped commands and returned output, including intermediate attempts. Command text can include source code. Elapsed time runs from the first wrapped command to the last response, and some trials overlapped. The harness exposed no provider usage for these sessions. Prompts, reasoning, model output outside the shell and billing are unmeasured. The [benchmark CLI](../content/cli-deployment/11-coding-benchmark.md) can import measured usage when a provider supplies it.
