# Give a coding agent a blueprint

Ask the agent to decide which records the app needs, who can access them and which questions are unresolved. Let the local Forest builder expand that decision into Go files, SQL, tests and API contracts. Keep the plan ID between tool calls so the agent can request only the details it needs.

Use the v0.7.0 CLI from [Build an application from a blueprint](/docs/cli-deployment/blueprints).

## Pick who proposes the model

An editor agent can supply a complete document to `forest_plan`. That route needs no second model call from Forest. The local planner also handles common domains without a key. To ask a provider from the CLI, set one key in your environment, then choose that provider explicitly.

| Flag | Key |
| --- | --- |
| `--ai openai` | `OPENAI_API_KEY` |
| `--ai anthropic` | `ANTHROPIC_API_KEY` |
| `--ai gemini` | `GEMINI_API_KEY` |

```bash
forest plan "Track authors, books and library loans. Ask about uncertain ownership." --ai openai
forest plan show
```

Use `--model` to override the provider's configured default. Each provider request sends your task, unresolved questions and a compact description of existing model names and field types. `--orm-context` adds selected Go declaration metadata. Forest omits recognized credential fields, defaults and database connection settings. Check that you are allowed to share these names and anything in your prompt.

The provider proposes new models, fields and `belongsTo` references. It cannot grant roles, return shell commands for execution or supply migration SQL. Review its choices. Unresolved `questions` block a build. You can edit the plan and remove each question after resolving it, or send a follow-up such as `forest plan "A loan belongs to one borrower and one copy" --ai openai --save`. Each invocation makes a fresh provider request. Save the exact proposal you reviewed instead of relying on a second invocation to repeat it.

## Apply exactly what you reviewed

In the application directory, redirect the preview to a private local file. Read `proposal`, including tenant columns, write policies, relationships and unresolved questions. Copy the `digest` from that reviewed output. The example expects it in `REVIEWED_DIGEST`.

```bash
forest plan "Add discounts" --dry-run --json > proposal.json
forest plan apply --digest "$REVIEWED_DIGEST" < proposal.json
forest plan show
forest plan diff
```

The digest ties the proposed schema to the plan path and its original contents. Use the same `--plan` on both commands if you chose a different destination. An edit to the saved plan, even a comment, invalidates the preview. Review a new one. Treat the digest as a check against changes, never as approval from another person. `apply` only saves the plan. It makes no provider request, generates no application files and runs no migrations. `show` identifies the currently saved file. The MCP build digest covers a separate step that also includes generated outputs.

## Start a dedicated MCP server

Create an empty directory for the new app or use a trusted, existing module. Point the editor's stdio connection at the installed v0.7.0 binary. Pin `--root` to that one application. For a connection that can only plan and inspect files, omit both permission flags.

```bash
forest mcp serve --profile blueprint --root /absolute/path/to/shop \
  --allow-write --allow-run
```

| Tool | Required access | Result |
| --- | --- | --- |
| `forest_plan` | Default | A cached draft, model names and pending questions |
| `forest_plan_validate` | Default | Design warnings, unresolved issues and optional normalized document |
| `forest_plan_diff` | Default | Proposed file changes, statement counts and review digest |
| `forest_build_status` | Default | Drift from the saved plan on disk |
| `forest_sdk_inspect` | Default | Public contract from the saved plan, optionally limited to one model |
| `forest_sdk_diff` | Default | Added and breaking changes, targets and files with drift |
| `forest_sdk_validate` | Default | Check `current`, `drift` and `blocked` before accepting a build |
| `forest_sdk_sync` | `--allow-write` | Applies the reviewed blueprint build with SDK targets |
| `forest_schema_inspect` | `--schema-dialect` | A private catalog and baseline ID |
| `forest_build` | `--allow-write` | Writes the reviewed plan and generated files |
| `forest_build_verify` | `--allow-run` | Go test counts, bounded failures and `verification` (`compiled_only`, `tests_passed` or `failed`) |
| `forest_build_repair` | Both permission flags | Restores missing output, tidies dependencies and retests |

`--allow-run` permits execution of project code, including tests, which may change files. Use a trusted workspace. The profile has no deployment or migration execution tool. Verification receives a limited environment. It still runs as your operating system user.

## Walk through a build

Call `forest_plan` with this tool input. Replace the task with a `document` string containing YAML or JSON to describe an arbitrary schema. A task and a document are mutually exclusive.

```json
{
  "task": "Track projects, users and tasks",
  "module": "example.com/trails",
  "rest": true,
  "graphql": true,
  "read": ["Task:admin:id,title,completed"],
  "include": ["tests", "sdk", "policies"]
}
```

1. Keep the returned `id` as the plan ID. Pass `{"id":"PLAN_ID","details":true}` to `forest_plan_validate` once to review the normalized schema, foreign keys and field access. Check that only `Task` is readable and no model accepts writes.
2. Call `forest_plan_diff` with `{"id":"PLAN_ID"}`. Ask for `details: true` when you need the SQL. Check the affected files and any `blocked` entries. Its `id` is the digest of the proposed changes and current project files.
3. After review, call `forest_build` with `{"id":"PLAN_ID","digest":"DIFF_ID"}`. Forest calculates the diff again. A changed file invalidates the digest. A changed source plan requires a fresh proposal.
4. Call `forest_build_verify` with `{}`. Check `failed` even when the tool returns structured output. For a missing generated file, use `forest_build_repair` with `{}`. Resolve code errors in the application itself.
5. Check `forest_build_status` with `{}`. A clean result has no creates, updates, removals or new SQL. Review and apply [migrations](/docs/cli-deployment/schema-inspection) separately.

To refine an unsaved proposal, pass its ID as `base` to a new `forest_plan` call. The server retains the last 12 drafts in memory. After a restart or eviction, call `forest_plan` with `{}` to reload `forest.yaml` or resubmit an unsaved draft.

## Update SDKs without sending the entire schema

For a saved plan, call `forest_sdk_inspect` with `{"model":"Order"}` to see the allowed fields, key and relationships. Use `forest_sdk_diff` to check the effect of a change. To add clients, call `forest_plan` with the following input.

```json
{"targets":["typescript","swift","kotlin","dart"]}
```

Call `forest_plan_diff` with the returned `id`. Review **all** proposed files, including server changes. Send the plan `id` and the diff's `id` as `digest` to `forest_sdk_sync`. An out-of-date preview requires a new diff. Finish with `forest_sdk_validate` and check that `current` is true. This checks generated files. Run the [client tests](/docs/sdks/universal-sdk) separately.

## Start from a database

The operator sets `FOREST_SCHEMA_URL` outside the conversation, then starts the same server with `--schema-dialect postgres`, `mysql` or `sqlite`. Prefer a dedicated metadata account. A tool argument cannot choose a host, credential or SQLite filename.

Call `forest_schema_inspect` with `{}`. The response includes a baseline ID, model names and warnings. When you need the individual fields, request `{"details":true}`. Metadata can contain business terms and literal defaults even though rows are never sampled. In an empty project, pass the baseline ID to `forest_plan` to grant selected reads.

```json
{
  "base": "CATALOG_ID",
  "rest": true,
  "read": ["Customer:admin:id,name"]
}
```

The first diff should have zero migration statements for unchanged tables. Check this before writing. The catalog stays private unless a policy grants access. The agent can now request a client or tests by name without retransmitting the database definition.
