# Test an agent's tool calls

A trail assistant can give the right answer after calling the wrong tool. Save one run and check the calls it made, the order they started in, and the resources it used. Regrade the run in CI without calling a model or repeating a tool's side effects.

## Run a complete example offline

Start at the root of a **Forest v0.6.0 or later** checkout. The demo uses a scripted model and a real in-process tool handler. You need Go and Make. You can leave every provider key unset.

```bash
make cli
work=$(mktemp -d)
./bin/forest traces demo --save "$work/trail.json"
```

The model asks for `trail_status`, receives `open`, then answers the visitor. Look for `"passed":true`, `"tools":["trail_status"]`, `"model_calls":2` and `"tokens":21`. The fake provider supplies token counts and no rate, so `missing_cost` is 2. The IDs and timings vary between runs. The file contains the execution metadata from this run. Choose a fresh path each time because `--save` refuses to overwrite files.

```mermaid
sequenceDiagram
    participant W as Trail assistant
    participant M as Scripted model
    participant T as trail_status
    participant E as Offline evaluator
    W->>M: Ask about the trail
    M-->>W: Request trail_status (6 tokens)
    W->>T: Read trail conditions
    T-->>W: Open
    W->>M: Supply tool result
    M-->>W: Answer (15 tokens)
    W->>E: Save finished spans
    E-->>W: Report tool order, usage and failures
```

## Prove a regression would fail

Set a 20-token budget and reuse the same file. This example deliberately exits with a failure. The script writes a JSON report to standard output so CI can save it even on a failed check.

```bash
cat > "$work/policy.json" <<'JSON'
{
  "required_tools": ["trail_status"],
  "forbidden_tools": ["close_trail"],
  "fail_on_tool_error": true,
  "max_model_calls": 2,
  "max_tokens": 20
}
JSON
./bin/forest traces grade --trace "$work/trail.json" --policy "$work/policy.json"
```

Expect `"passed":false` and `"failures":["tokens exceed 20"]`. Change `max_tokens` to 21 and run the grade command again. The exact limit passes. The grader never executes saved tool calls. A saved run tests the recorded behavior. To test a change to your code, run the changed assistant with a scripted model and record a **fresh** trace.

## Decide what a pass means

| Check | What Forest measures |
| --- | --- |
| Root outcome | The single root span must have succeeded. This check always runs. |
| `required_tools` | Successful calls in the listed order by start time. Extra calls may occur between them. Repeating a name requires another call. |
| `forbidden_tools` | Any attempted call to a listed tool fails, including an attempt that returned an error. |
| `fail_on_tool_error` | Fails on a tool error or cancellation. MCP resource and prompt reads are excluded from the tool checks. |
| `max_model_calls` | Counts model spans, including individually traced retry attempts. |
| `max_tokens` | Counts each model span once. Parent summaries and cache or reasoning breakdowns do not add to the total. |
| `max_cost_usd` | Sums recorded model costs. A missing price or token measurement fails the corresponding enabled budget. |

A zero numeric limit disables that check. Each enabled field and the root outcome count once. The score is the fraction that passed. Any failed check fails the gate. A missing measurement differs from a measured zero. For example, enabling a cost cap on the demo fails because both model prices are unknown.

## Record your own application

Attach a [memory store](/reference/trace#NewMemoryStore) to the context before running the assistant. Pass that context to `ai.GenerateText` or the agent. End the root span before reading the store. This fragment assumes `request` is an `ai.GenerateTextRequest` and the surrounding function returns an error.

```go
store := trace.NewMemoryStore(1)
recorder := trace.MetadataOnly(store)
run, root := trace.Start(trace.WithAdditionalRecorder(ctx, recorder), trace.KindWorkflow, "trail")
_, runErr := ai.GenerateText(run, request)
root.End(runErr)
spans, ok := store.Trace(root.TraceID)
if !ok {
    return errors.New("trace missing")
}
report, gateErr := eval.EvaluateTrajectory(spans, eval.TrajectoryPolicy{
    RequiredTools: []string{"trail_status"},
    ForbiddenTools: []string{"close_trail"},
    MaxModelCalls: 2,
})
if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
    return err
}
return errors.Join(runErr, gateErr)
```

Save the projected slice with `json.NewEncoder(file).Encode(spans)`. For JSONL, wrap a [FileRecorder](/reference/trace#NewFileRecorder) in [trace.MetadataOnly](/reference/trace#MetadataOnly) when attaching it to the context and close the underlying file recorder before grading. The wrapper removes messages from start and end records. Other recorders keep their own settings. Keep tool, model and agent names free of sensitive values.

## Run the gate in CI

Save your reviewed metadata fixture and policy under `testdata`. On each build, generate a new file for the candidate if you want to check its behavior. Let the nonzero status stop the job and upload `report.json` even on failure.

```bash
./bin/forest traces grade --trace testdata/trail.json \
  --policy testdata/trail-policy.json > report.json
```

The CLI accepts a JSON array of Forest spans or one FileRecorder JSONL file, up to 64 MiB. Select a run with `--trace-id` when the file contains several. Supply a complete tree, combining rotated files in order when needed. Up to 50,000 spans are supported in the selected trace. The policy is a JSON object up to 64 KiB. Unknown fields, repeated keys and malformed or unfinished traces cause a command error without a grade. A disconnected child can be detected. A span that was never recorded cannot be detected, so disable sampling for regression tests.

Use [model evaluations](/docs/ai-workflows-mcp/evaluations) to score the final answer separately. To inspect a run from another process and attach a versioned score, [connect TrajectDB](/docs/ai-workflows-mcp/trajectdb).
