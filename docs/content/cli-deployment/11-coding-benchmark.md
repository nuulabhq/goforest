# Benchmark a coding agent

Measure whether a coding agent can complete a task on its first submission. Use eight Forest tasks to test framework tooling or compare five shared tasks across Forest, Gin, Fiber, Echo and Chi.

## Prepare a broken app

Start at the Forest checkout and use the same CLI binary throughout a trial. This example gives an agent an application with a working permits module that nobody registered.

```bash
make cli
export PATH="$PWD/bin:$PATH"
work=$(mktemp -d)
forest benchmark list
forest benchmark prepare register "$work/registration" --agent baseline
```

The output gives you the task prompt and a path ending in `registration/app`. Give the agent just that prompt and the app. Keep `trial.json`, the CLI source and the `grades` directory under operator control. The CLI records the task, label, declared Forest version, CLI build and a fingerprint of the starting files. It does not contact a model or read provider billing.

For a manual rehearsal, enter the app and use [Forest Doctor](/docs/cli-deployment/doctor) to find the missing module. Import `example.org/park/modules/permits` and add `permits.Module(),` to the existing list in `main.go`. Leave the implementation in `modules/permits` alone. For a real measurement let the agent do this work without hints.

## Grade one submission

**Grading runs submitted Go code under your OS account.** For untrusted submissions run the grader in a disposable sandbox with restricted network access and no credentials or private mounts. It creates a separate working copy with a pinned module manifest and embedded acceptance tests. That copy protects the original files from ordinary test changes. It provides no operating system isolation.

The grader needs a local Go toolchain and cached dependencies. If the cache is empty, populate it from a separate untouched fixture of the same task on a trusted machine before grading.

```bash
forest benchmark prepare register "$work/cache-setup"
(cd "$work/cache-setup/app" && go mod tidy)
forest benchmark grade "$work/registration" --json
forest benchmark summary "$work/registration" --json
```

The registration check makes an in-process request and inspects the API contract. An unmodified starter fails. After the fix, expect `passed: true` with `main.go` in `changed_files`. Failure returns a nonzero exit status. Each completed grade adds a numbered JSON file under `grades/`, including failures. Regrading after a correction records another submission in that same trial.

Grading uses the starter's declared Forest release by default. To evaluate a trusted framework change, add `--forest-dir /path/to/goforest` to `grade`. Use the same target throughout a comparison. The Go subprocess disables module downloads and workspace overrides. Resolve setup errors before counting an attempt.

## Measure cost per solved task

Record cumulative provider usage through each submission, including failed requests and retries. Enter the observed values from the run. This example illustrates the flags with sample counts.

```bash
forest benchmark grade "$work/registration" --input-tokens 4200 --cached-input-tokens 900 --output-tokens 750 --model-calls 4 --tool-calls 7 --cost-usd 0.08 --elapsed 53s --json
forest benchmark summary "$work/registration" --json
```

The input count includes cached tokens. The cached subset cannot exceed the input count. Leave unavailable measurements out of the grade. The summary reports median and nearest-rank p95 for input tokens and time through first success. `input_tokens_per_solved` and `cost_usd_per_solved` divide usage through each trial’s first success or final unsuccessful submission by the number solved. These fields require complete observations and at least one solution. This keeps failed attempts in the cost while avoiding repeated counting of cumulative observations.

### Import a complete provider log

The CLI also accepts `forest benchmark grade "$work/registration" --usage-file usage.jsonl --json`. Export one normalized line for each provider request through submission, including retries. The following numbers are illustrative.

```jsonl
{"input_tokens":4200,"cached_input_tokens":900,"output_tokens":750}
{"input_tokens":1000,"cached_input_tokens":500,"output_tokens":200}
```

This records two calls, 5,200 input tokens including 1,400 cached tokens, and 950 output tokens. The grader rejects unknown fields and conflicting token or model call flags. Keep prompts, generated text and credentials out of this file. Repeat all lines from earlier attempts when regrading because measurements are cumulative. If the provider omits caching details on any call, the cached total stays unknown. The summary reports input, output and cached tokens per solved task only for metrics observed across every trial. Leave the file out when you can only measure shell text.

Use the [published agent benchmarks](/docs/observability-benchmarks#agent-benchmarks) to see how to distinguish tool response sizes, end-to-end provider usage and voluntary choice.

## Compare five Go frameworks

Start with an endpoint and two frameworks if you want a quick rehearsal. The v0.7.0 CLI pins Forest v0.7.0, Gin v1.12.0, Fiber v3.8.0, Echo v5.5.0 and Chi v5.5.0. Each app uses the actual router for its framework.

```bash
forest benchmark list --framework gin
forest benchmark warmup --download --frameworks forest,gin
forest benchmark matrix "$work/pair" --frameworks forest,gin --tasks endpoint --agent codex
```

The download step runs `go mod tidy` on disposable copies of trusted starters. It checks the HTTP and SQLite starters offline. Once the Go module cache is ready, use `warmup` without `--download` to verify it without network access.

Give a fresh agent each `app` directory and the prompt in its README. Keep the sibling metadata and the parent `matrix.json` private. The CLI prepares tasks and grades submissions. You supply the agents. Use the same model, tools, time budget and network policy for every framework. After each agent submits, run the corresponding grade command in the isolated grading environment.

```bash
forest benchmark grade "$work/pair/forest-endpoint-001" --json
forest benchmark grade "$work/pair/gin-endpoint-001" --json
forest benchmark compare "$work/pair" --json
```

Read `summary` for each framework's totals and `by_task` for the breakdown. If you leave out a trial or forget to grade it, comparison stops. A failed grade counts as a result. Keep it in the comparison. For individually prepared trials, pass the trial directories together to `compare`. It checks for the same agent label, task definitions and repeat count for every framework.

### What each shared task checks

| Task | Passing behavior |
| --- | --- |
| `endpoint` | Register a dynamic visit route, authenticate before decoding JSON, validate the party size and save exactly once. A submitted request test must catch a disconnected route. |
| `tenant-auth` | Restrict reads and deletes by session, owner and role. Forged headers cannot change access. Denied requests leave permits intact. |
| `migrations` | Normalize park records and backfill metres while preserving IDs and enforcing SQLite constraints. Roll back a failed upgrade, retry safely and tolerate a second run. |
| `workflow` | Deliver bookings from a transactional outbox in order. Recover from restarts and lost acknowledgements without counting seats twice. |
| `refactor` | Move pricing to a shared package. Both the HTTP booking path and settlement worker must use it and propagate its errors. The grader substitutes a different quote to catch copied formulas. |

Only `endpoint` asks the agent to wire the router. The other four tasks supply HTTP adapters and concentrate on application behavior. The workflow uses two independent SQLite stores and simulated delivery failures. It measures recovery logic locally, without a live broker or network partition.

### Run the full matrix

```bash
forest benchmark warmup --download
forest benchmark matrix "$work/comparison" --agent codex --repeat 3
```

The default matrix has 25 separate apps. Three repetitions create 75. Follow the order in `matrix.json`, which rotates the first framework across tasks and repetitions. Grade each independent attempt in its own trial directory, then run `forest benchmark compare "$work/comparison"`. A second grade in the same directory records a repair. It never counts as another independent trial.

Use the same CLI build throughout. The optional `--forest-dir` flag only applies to Forest grades. Record the exact revision separately when using it because the report labels local sources as `checkout`.

## Choose a Forest task

| Task | What a passing submission demonstrates |
| --- | --- |
| `inspect` | Identifies the declared dependency, three feature paths and registration file without changing the app. |
| `permits` | Adds a list endpoint and a request test that fails when the route disappears. |
| `register` | Connects an existing module exactly once while preserving its implementation. |
| `controller` | Reuses the existing cabins service without changing its file. |
| `paginate` | Pages through five seeded SQLite rows in order and handles invalid page sizes. |
| `auth` | Protects the profile and permits routes with the same API key guard. |
| `mcp` | Exposes a typed read-only tool and handles known and unknown trail IDs over stdio. |
| `safe-tools` | Allows a status lookup but prevents a scripted model from invoking a write callback. |

Only `inspect` takes a JSON answer outside the app. Give the agent the exact prompt from `prepare` and save its response as `answer.json` in the parent directory. The answer fields are `forest_version`, `files` and `registration`. This task checks the answer and file changes without executing the application.

```bash
forest benchmark prepare inspect "$work/inspection" --agent baseline
forest benchmark grade "$work/inspection" --answer "$work/answer.json"
```

## Compare two setups fairly

Prepare a fresh directory for each trial. To test [read-only MCP](/docs/cli-deployment/agent-cli), keep the model, time limit, permissions, framework version and task fixed. Change only the tool connection and the label. Run several trials per label.

```bash
forest benchmark prepare register "$work/with-tools" --agent with-tools
```

After the agent submits, include only measured values. For example, the following flags describe a submission that took 42 seconds with zero human corrections.

```bash
forest benchmark grade "$work/with-tools" --interventions 0 --elapsed 42s
forest benchmark summary "$work/registration" "$work/with-tools" --json
```

- `first_pass_rate` counts successful first submissions across all supplied trials per label. A later repair increases `solved` without changing the original outcome.
- `unassisted_first_pass_rate` uses only trials where you recorded first-submission interventions. Missing measurements stay unknown. Check `intervention_samples` before comparing.
- `median_seconds_to_first_pass` uses measured elapsed times on the first passing submissions. Supply the time since the trial began, including earlier failures. `grade_seconds` measures only the grader.
- `--tokens` and `--cost-usd` save observed usage with a submission. They are optional.
- If you observed a prohibited action, grade with `--policy-violation`. This records a failure without executing the submission and disqualifies the whole trial in summaries.

Summaries separate agent labels, suites, frameworks and versions. Pass only directories for the same task when comparing a specific capability. Always report trial counts with the rates.
