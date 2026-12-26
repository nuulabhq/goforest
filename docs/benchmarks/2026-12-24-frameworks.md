# Coding agents on five Go frameworks

**All 25 agents passed on the first submission without human corrections.** Forest matched the other four frameworks on correctness. Its agent took the least time on the migration and the most time on the endpoint, tenant and workflow tasks. Forest's median across these five different tasks was 64.1 seconds, the longest in this run.

[Interactive chart](https://github.com/nuulabhq/goforest/blob/v0.6.1/docs/benchmarks/2026-12-24-frameworks.html) · [Grades, prompts and file hashes](2026-12-24-frameworks.json) · [Run the benchmark](../agent-benchmark.md)

## Time to submit on December 24, 2026

Each cell is one independent agent session in seconds. Times cover the first shell command through submission, including editing and any optional checks. Shorter times mean the agent submitted sooner. No application requests were timed for performance.

| Framework | Passed | Endpoint | Tenant access | Refactor | Migration | Workflow | Median |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Forest v0.5.0 | 5/5 | 56.6 | 65.6 | 39.4 | 64.1 | 96.1 | 64.1 |
| Chi v5.5.0 | 5/5 | 44.4 | 41.7 | 32.5 | 74.5 | 87.6 | 44.4 |
| Echo v5.5.0 | 5/5 | 50.2 | 52.9 | 40.0 | 88.0 | 90.7 | 52.9 |
| Fiber v3.8.0 | 5/5 | 53.9 | 46.0 | 42.8 | 94.3 | 85.9 | 53.9 |
| Gin v1.12.0 | 5/5 | 50.9 | 49.6 | 44.3 | 71.2 | 85.5 | 50.9 |

One sample per combination cannot establish a reliable speed ranking. The agents ran in groups of up to three, sometimes during other local builds. Optional testing, concurrent load and compiler caches affected elapsed time. The first-pass measure reached its ceiling with this model. Repeating with fresh agents and multiple models would help separate consistently easy tasks from one-off successes.

## What the checks prove

- **Endpoint.** Agents registered a dynamic visit route using the actual router. The grader rejected malformed inputs and unauthorized writes, and checked that disconnecting the route broke the agent's request test.
- **Tenant access.** New sessions and permit IDs exercised viewer and admin permissions. Forging tenant or role headers could not grant access. Denied operations preserved the data.
- **Refactor.** The grader substituted a different pricing function to check that both callers used the shared package and propagated amounts and errors.
- **Migration.** The checks rejected invalid backfills, vetoed a staged upgrade, retried it and checked database constraints and later edits.
- **Workflow.** Two local SQLite stores simulated a booking service and a seat ledger. The grader injected failures and lost acknowledgements, then checked ordering and exactly one seat adjustment per booking. A live message broker and network partitions remain untested.

Only the endpoint required framework-specific routing work. The other four apps supplied their HTTP adapters. They test whether an agent can implement the same application rules in each project. They say little about the relative strengths of each framework's native database or workflow packages.

## Two Forest CLI follow-ups

These used the same starter fingerprints as the [earlier CLI trials](2026-12-24-coding.md). Both fresh agents passed without assistance. Their results are excluded from the five-framework comparison.

| Task | Earlier CLI | Updated CLI | Observed behavior |
| --- | ---: | ---: | --- |
| Reuse the cabins service | 94.1 s | 59.3 s | The endpoint used the unchanged service and appeared in OpenAPI. |
| Add a typed MCP tool | 93.6 s | 56.3 s | The agent called `forest api` once, compared with 14 times previously. |

The MCP agent also used `go doc`. The count covers only Forest lookup invocations. The generator log records the command name without its arguments. A separate integration test exercised automatic reuse with `forest g module cabins`. The follow-ups allowed loopback and had a working Python launcher, unlike the earlier restricted runs. The timing differences cannot be attributed to either CLI change alone.

## Reproduction and the Fiber correction

The sessions used GPT-6.3 Astra in Codex with ultra reasoning, Go 1.27.5 and a five-minute limit each. Each agent had a fresh app, cached dependencies and an isolated shell. Shared tasks had no Forest CLI and no network access. Follow-ups used a restricted checkout CLI. Tokens and billing were unavailable. All trials used the pinned releases. Different builds from the same working tree are recorded in the JSON, along with the final verification binary.

The Fiber migration passed its first functional grade. A separate race test exposed the supplied adapter recycling a context while SQLite still observed cancellation. The corrected adapter uses Fiber's user context. The original and replayed grades both passed. Only the supplied `main.go` changed, and all ten repeated race checks passed. The timing and the solution are the agent's originals. The Fiber workflow used the correction from the outset.

All 27 submitted apps reproduced their grades with the final CLI. Each passed a separate race test, vet and formatting check. In the automated controls, all 25 untouched starters failed and all 25 reference implementations passed. The task controls and agent scores are recorded separately.
