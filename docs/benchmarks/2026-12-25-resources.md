# What saved agents work in Forest?

On December 25, 2026 we ran 39 coding sessions. All 39 submissions passed the independent grader. Generating an orders API reduced median command text by **55.1%**. Requiring Forest tools to edit two existing services increased median shell output. All nine agents free to choose a framework picked Chi.

[Explore the individual models](2026-12-25-resources.html) · [Download the measurements and source fingerprints](2026-12-25-resources.json) · [Earlier application run](https://github.com/nuulabhq/goforest/blob/v0.6.1/docs/benchmarks/2026-12-25-next.md)

## Adding an orders API

Each agent started with a fresh project, a router constructor and the same local Forest dependency. The brief called for five operations, router-local storage, concurrent requests, strict JSON, trimmed names of up to 120 characters, sorted pagination and tests. The manual condition allowed every library helper. The assisted conditions requested a preview, generation and verification.

| Workflow | Trial IDs | Passed | Seconds | Output tokens | Command tokens | Final Go file tokens |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| By hand | 31–33 | 3/3 | 56.80 | 4,408 | 1,951 | 2,010 |
| First template | 34–36 | 3/3 | 39.55 | 2,469 | 1,122 | 2,265 |
| Corrected template | 37–39 | 3/3 | 31.15 | 2,853 | 876 | 2,248 |

Two agents found that validation could reject a valid 120-character name padded with spaces. They fixed it before submitting. The independent suite had missed this boundary. We changed the template to trim first, added tests for 120 and 121 Unicode characters and ran three fresh sessions. Both sets of results are retained. The final template produced more code than the median handwritten solution, while reducing median output by 35.3% and elapsed time by 45.2%.

The benchmark used a public, in-memory resource. [The tenant example](../content/cli-deployment/12-resource-generation.md) separately shows how to deny access until a trusted resolver verifies the tenant. Neither example supplies a persistent database.

## Modifying existing applications

Every model extended a support desk with escalation and a SQLite shop with merchandise returns in each of three conditions. All 18 submissions passed their independent checks, including 135 acceptance groups and 18 contention tests. The two assisted workflows included a generated project summary and a task lookup. MCP reused a dedicated server within each session.

| Workflow | Trial IDs | Passed | Seconds | Output tokens | Command tokens |
| --- | --- | ---: | ---: | ---: | ---: |
| Go tools | 07–09, 16–18 | 6/6 | 58.37 | 6,309.5 | 2,309 |
| CLI required | 22–27 | 6/6 | 59.92 | 6,899.5 | 2,407.5 |
| CLI and MCP required | 10–12, 19–21 | 6/6 | 57.43 | 6,888 | 2,309.5 |

The combined workflow returned **9.2% more output** than Go tools. Its median matched the previous run. The small differences in elapsed time are inconclusive. In three additional support sessions (13–15), the agents could use either Forest tool. All three passed without invoking either one.

### Where compact output helps

We measured individual operations separately. With execution enabled and no external catalogs, the task profile listed three tools in 286 tokens. The code profile listed eight in 765. A passing support test went from 68 tokens to 9 using `forest test --agent`. Returns went from 58 to 9. A budgeted `StrictJSON` lookup took 133 tokens against 1,169 with the full example. A signature and a working example answer different questions. Use [task context](../content/cli-deployment/13-task-context.md) for discovery when you need it. If you already know the target file, start there.

## Selecting a framework

The choices were Chi, Echo, Fiber, Forest and Gin. Each model received a different seeded ordering, kept consistent for its three briefs. The manifests were cached offline. The grader identified the selection by matching each submitted module file against the original choices.

| Brief | Trial IDs | Chose Chi | Chose Forest | Passed |
| --- | --- | ---: | ---: | ---: |
| Library API, module list | 01–03 | 3 | 0 | 3/3 |
| Same library API, short API summaries | 04–06 | 3 | 0 | 3/3 |
| Authenticated tenant tickets, strict JSON and pagination, summaries | 28–30 | 3 | 0 | 3/3 |

The short summaries mentioned Forest's standard HTTP handlers and strict JSON helper. They did not expose the full documentation or generated application workflow. These observations cannot establish general preference or compare the speed of five implementations. The [earlier cross-framework benchmark](2026-12-24-applications.md) assigned the frameworks directly.

## HTTP runtime

We alternated the order of the published v0.5.0 library and the development checkout across nine rounds. Each run sent 24,000 in-process requests per workload with four workers and six Go processors. Health used a minimal endpoint. The mixed workload comprised 25% health, 50% authenticated cached reads and 25% SQLite list requests with related data. All **864,000** requests completed without HTTP errors.

| Workload | Build | Requests/s | p95 µs | p99 µs | Allocations/request |
| --- | --- | ---: | ---: | ---: | ---: |
| Health | v0.5.0 | 717,603 | 19.125 | 83.500 | 41 |
| Health | Checkout | 679,474 | 21.792 | 91.750 | 40 |
| Mixed | v0.5.0 | 19,488 | 707.792 | 920.375 | 365 |
| Mixed | Checkout | 19,535 | 708.708 | 919.708 | 366 |

Mixed p95 changed by 0.13%. Health p95 rose 13.9% and throughput fell 5.3%. Coding tasks overlapped with this measurement. The numbers include in-process recorder overhead and exclude the network.

### Repeat after the coding and browser tests finished

We rebuilt the checkout binary and repeated the same nine alternating rounds. The second **864,000** requests also completed without HTTP errors. The two runs are separate in the JSON under `runtime` and `runtimeRepeat`.

| Workload | Build | Requests/s | p95 µs | p99 µs | Allocations/request |
| --- | --- | ---: | ---: | ---: | ---: |
| Health | v0.5.0 | 719,836 | 18.625 | 84.708 | 41 |
| Health | Checkout | 709,087 | 19.625 | 84.791 | 40 |
| Mixed | v0.5.0 | 19,634 | 702.125 | 909.333 | 365 |
| Mixed | Checkout | 19,607 | 702.333 | 909.834 | 366 |

The health endpoint again ran slower. Its median p95 increased by 1 µs (5.4%) and throughput fell 1.5%. Mixed p95 increased 0.03%. The change in the size of the health gap between runs makes it worth repeating on a dedicated host before setting a performance threshold.

## How to read the results

- GPT-6.3 Astra, GPT-6.2 Sol and GPT-6.1 Terra each attempted each task and condition once. All belong to one model family. Up to three agents ran concurrently. These small samples are descriptive.
- A pass required an independent suite under `go test -race`, preservation checks and at least one passing new test. Where required, the grader also inspected tool events. The agent could run tests and correct its work before submission. Replays of older submissions are excluded.
- All aggregate times and token counts are medians. Time spans the first wrapped shell command through the end of the last one. Output covers the combined standard output and error streams. Commands include edits. Final file counts include the entire contents of changed Go files, including generated tests.
- We used `tiktoken` 0.11.0 with `o200k_base`. Provider usage was unavailable. These figures exclude the initial prompt, reasoning, chat history, caching and billing. Adding command and output medians cannot recover a median session cost.
- The machine was an Apple M5 Max running Go 1.27.5 on macOS arm64. The development snapshot used local changes over `2778ed5`. The JSON identifies the source subset used for grading and both CLI binaries by SHA-256. IDs 37–39 use the corrected generator. Later edits to documentation and API metadata are outside the frozen agent snapshot.
