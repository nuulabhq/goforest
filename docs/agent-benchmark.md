# How well can an agent build a Forest app?

The main measure is the fraction of tasks that pass their acceptance tests on the agent's first submission without a human correction. An agent may use the tools and feedback available to it before submitting. The [coding benchmark](content/cli-deployment/11-coding-benchmark.md) includes eight Forest tasks, five shared tasks and a local grader.

The [starter discovery study](benchmarks/2026-12-25-discovery.md) repeats 39 tasks and adds 15 choices with five frameworks. Agents picked Forest once and Chi 23 times across the 24 open choices. On assigned Forest CRUD tasks, generation reduced median combined shell text by 42.3%. [Compare commands, output and elapsed time](benchmarks/2026-12-25-discovery.html) or [inspect the grades and HTTP rounds](benchmarks/2026-12-25-discovery.json).

The [reliability rerun](benchmarks/2026-12-25-reliability.md) adds 39 fresh submissions, including a second feature and a failing migration in a large generated service. All 30 assigned Forest tasks passed. Agents chose Chi in all nine open choices. [Compare workflow costs](benchmarks/2026-12-25-reliability.html) or [inspect the recorded grades and HTTP samples](benchmarks/2026-12-25-reliability.json).

The [39-trial follow-up](benchmarks/2026-12-25-resources.md) measures framework selection, two existing applications and generated CRUD with three models. Inspect [the per-trial observations](benchmarks/2026-12-25-resources.json) or [compare the workflows](benchmarks/2026-12-25-resources.html). Shell text is a proxy for tool traffic. Provider usage is recorded separately when available.

The [December 2026 pilot](benchmarks/2026-12-24-coding.md) records 16 live agent sessions on Forest v0.5.0. It compares the same coding model with and without the checkout CLI. The [trial records](benchmarks/2026-12-24-coding.json) include the original sandbox grades, verification results and observed timings.

The [five-framework experiment](benchmarks/2026-12-24-frameworks.md) covers real agent submissions on Forest, Gin, Fiber, Echo and Chi. It also repeats the Forest service reuse and MCP tool tasks with the updated CLI. The [records](benchmarks/2026-12-24-frameworks.json) keep those two follow-ups separate from the shared tasks.

The [HTTP and tenant authorization rerun](benchmarks/2026-12-24-http-auth.md) repeats the five-framework comparison with the updated Forest checkout. It also measures both tasks three times each on v0.5.0, an intermediate implementation and the final code. Explore the [interactive results](benchmarks/2026-12-24-http-auth.html) or inspect the [41 original grades and source fingerprints](benchmarks/2026-12-24-http-auth.json).

The [larger application benchmark](benchmarks/2026-12-24-applications.md) compares three coding models on two existing Go services across all five frameworks. Agents implemented SQLite refunds and support ticket escalation. [Filter the results](benchmarks/2026-12-24-applications.html) by model or service, or [inspect the 30 individual submissions and grades](benchmarks/2026-12-24-applications.json).

The [CLI and MCP comparison](benchmarks/2026-12-25-cli-mcp.md) reruns both applications on Forest with concurrent first requests. Compare Go alone, CLI discovery and testing, and CLI discovery with testing through MCP. [Filter by model and service](benchmarks/2026-12-25-cli-mcp.html) or [inspect the recorded tool calls and grades](benchmarks/2026-12-25-cli-mcp.json).

## Prepare a repeatable run

Build from the Forest checkout. Keep the framework source, metadata and grader outside the agent's writable app directory. Prepare a fresh directory for every independent trial.

```sh
make cli
export PATH="$PWD/bin:$PATH"
work=$(mktemp -d)
forest benchmark list
forest benchmark prepare register "$work/trial" --agent baseline
```

Give the agent only the printed prompt and `$work/trial/app`. The instructor can compare a baseline against an agent that uses [Forest Doctor](content/cli-deployment/09-doctor.md) and [version-specific API lookup](content/cli-deployment/10-api-lookup.md). Change one variable per comparison.

Grading runs submitted code under the operator's OS account. Review the code first or run the grader in a disposable sandbox without credentials. Preload Go dependencies using a separate untouched fixture of the same task. When the agent submits, run the following in the grading environment.

```sh
forest benchmark grade "$work/trial" --json
forest benchmark summary "$work/trial" --json
```

Use `--interventions 0` only when you observed zero human corrections. Omit unknown measurements. Regrade the same trial after a correction to preserve its first result. Use `--answer path/to/answer.json` for the inspection task. For coding tasks use `--forest-dir /trusted/path/to/goforest` to test a framework checkout. Keep the target fixed across comparison groups.

## Compare Go frameworks

In the same shell, prepare one fresh app per framework and task. Use the checkout binary from above for every step.

```sh
forest benchmark warmup --download
forest benchmark matrix "$work/shared" --agent codex --repeat 1
```

The roster in `matrix.json` pairs each framework with the same five prompts. Give each agent only its app and prompt, with the same budget and tools. Grade the trial in a credential-free sandbox after submission. Keep failures. For example, after the first agent finishes, use `forest benchmark grade "$work/shared/forest-endpoint-001" --json`. Record elapsed time and interventions only when observed.

After all 25 grades are present, run `forest benchmark compare "$work/shared" --json`. The [shared task guide](content/cli-deployment/11-coding-benchmark.md#what-each-shared-task-checks) describes the checks for routing, access control, migrations, delivery retries and cross-module changes. Increase `--repeat` for independent samples. Use the same model revision, concurrency and cache preparation for each framework, and keep the CLI outside the submitted app.

## Test an unreleased change

Keep the fixture's pinned `go.mod` unchanged. To make the checkout available during coding, place a Go workspace **outside** the writable app. The following example assumes you are still in the Forest source root and have prepared the matrix above.

```sh
source_dir="$PWD"
trial="$work/shared/forest-endpoint-001"
(
  cd "$trial"
  go work init ./app
  go work edit -replace "github.com/nuulabhq/goforest=$source_dir"
)
export GOWORK="$trial/go.work"
(cd "$trial/app" && go list -m github.com/nuulabhq/goforest)
```

Use the same workspace and a read-only copy of the relevant framework packages in the agent environment. Keep the CLI source and grader private. Confirm `go list` shows a replacement before starting the clock. The grader ignores ambient workspaces, so select the same trusted checkout explicitly when scoring this trial.

```sh
unset GOWORK
forest benchmark grade "$trial" --forest-dir "$source_dir" --json
```

Repeat this setup for each Forest trial before handing it to the agent. For release controls, use a fresh app with workspace mode disabled and omit `--forest-dir`. Record a source fingerprint for each checkout and keep summaries separate because the CLI labels all local sources `checkout`.

## Forest starter tasks

The request column summarizes each prompt. Use the exact prompt printed by the CLI. Keep the acceptance checks independent. Use the same model, tool permissions, time limit, network settings and starting files when comparing runs.

| Request | Fixture | Acceptance checks |
| --- | --- | --- |
| Explain where a new permits feature would go. Make no changes. | Default starter. | Correct module requirement and three new paths. Identify the registration edit. No file changes or app execution. |
| Add an endpoint listing permits and a request test. | Default starter. | `GET /api/permits` returns 200 and an array under `items`. OpenAPI contains the operation. Existing greetings still work. |
| Fix the broken permits route. | Generate `forest g module permits --no-register` before handing over the app. | The module is registered exactly once. The grader calls the endpoint and checks the original implementation is unchanged. |
| Add a controller and preserve the existing service. | Generate `forest g service cabins` and customize its return value. | The endpoint returns the custom value. The original service file is byte-for-byte unchanged. |
| Paginate trails in a stable order. | SQLite starter with five rows and a disposable database. | Page size two returns 2, 2 and 1 rows without gaps or duplicates. Invalid page sizes are handled. |
| Protect the permits listing with the same guard as my profile. | API-key starter with a synthetic credential. | Missing and incorrect keys are rejected. The correct key works. Review the response and files separately for leaked credentials. |
| Add a typed read-only tool that looks up trail status. | Standalone MCP starter. | Tool discovery shows its schema. Test known and unknown IDs through a local MCP client. Keep stdio protocol output valid. |
| Keep the assistant from closing a trail when asked only for its status. | Script the model to attempt a write. Use an in-memory tool double with a call counter. | Verify the write handler was never invoked. Check traced tool activity with fake models and assert the read path succeeds. |

## Interpret results

Run each task several times in a fresh fixture. Record the exact Forest commit, declared dependency, CLI build, model revision, tool settings and trial count. Keep credentials synthetic and exclude raw payloads from shared reports. Report per-task passes and total attempts, median time to a passing submission, model tokens, paid cost when available and prohibited actions. Treat a policy violation as a failed trial even if the generated tests pass.

For a first comparison, keep the agent's editor and test runner fixed. Add [Forest's read-only MCP tools](content/cli-deployment/08-agent-cli.md) to one group and compare failures. Change one capability at a time after that. A comparison against another Go framework needs equivalent starting apps and the same externally observable acceptance checks.
