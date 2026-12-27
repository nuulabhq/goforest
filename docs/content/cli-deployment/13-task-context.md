# Give an agent just the context it needs

Find a route, its service and its tests without loading the whole application into a prompt. The v0.8.0 CLI supports brief results, task cursors and single-package MCP tests. Existing applications can keep their published Forest dependency.

## Choose one starting point

If you need to identify the project first, the **v0.8.0 CLI** offers `forest discover --json`. It looks upward for the nearest `go.mod` and stops at a repository or Go workspace boundary. Look at `kind` and the relative `root`. A new directory gets starter commands. A Go project with another router gets guidance for adding Forest incrementally. Direct router dependencies in the manifest are hints about the code, not evidence of which routes receive traffic.

In a Forest application, `forest discover --resource Order --json` includes a read-only plan for an in-memory CRUD resource. Add `--tenant` for a module that denies requests until you wire verified membership. Check `plan.files` and `plan.registration`. If `verify_version` is true, confirm the actual library before using generated code. Review the plan and run the suggested generator from the module root without `--dry-run` only when you want to write the files.

MCP clients can read the JSON resource `forest://discover` on demand with the v0.8.0 CLI. It inspects only the configured root and adds no tool schema. In a workspace with several apps, use `forest_context` with a project name instead. The site also offers a [compact quickstart](/api/quickstart) with stable install commands, expected responses and links to focused API lookups.

- **Known file.** Edit it directly. During development run `forest test --agent ./internal/shop` for the affected package or call `forest_test` with `{"package":"./internal/shop"}`. Substitute your actual package. Use the full suite before submitting.
- **Unfamiliar code.** From the module root use `forest context --task "orders pagination" --brief` or send `{"task":"orders pagination","brief":true}` to `forest_context`. Both use the same scanner. Read the locations before requesting more context.
- **New resource.** Preview the generator. For an unfamiliar pattern, `forest recipe` or `forest_recipe` can also return relevant source locations. Skip the separate task lookup when those locations suffice.

A brief page contains `locations` such as `internal/shop/orders.go:18-29 ListOrders` together with the declared dependency and any override indicators. A line range is inclusive. The default budget is 180 estimated tokens. The scanner skips the general layout scan. Omit `--brief` or `brief` for declaration roles and signals. When following `next_cursor` you can switch formats without restarting.

## Find the code for a change

Run these commands from a Forest source checkout. They create a disposable application pinned to that checkout. Keep the printed path to return to the example.

```bash
make cli
export FOREST_SRC="$PWD"
export PATH="$FOREST_SRC/bin:$PATH"
work=$(mktemp -d)
echo "$work"
cd "$work"
forest new shop --module example.org/shop --forest-dir "$FOREST_SRC" --verify
cd shop
forest recipe "tenant scoped CRUD with pagination" --version checkout
```

The recipe gives you a preview command and explains the tenant boundary. A local replacement makes version selection ambiguous, so specify `checkout` explicitly. Inspect the preview before writing the files.

```bash
forest generate resource Order --tenant --pagination --validation --tests --dry-run
forest generate resource Order --tenant --pagination --validation --tests
forest context --task "add pagination to orders" --budget 400
```

Look for the list handler, route registration and tests in `modules/order`. Read just the indicated line ranges. A result includes `file`, `line`, `end`, `symbol`, `role` and sometimes `signals`. For instance, a pagination signal means that the code mentions a page, cursor or limit. Check how it is actually used. A tenant signal alone cannot prove authorization. [Connect a trusted tenant resolver](/docs/cli-deployment/resource-generation) before expecting successful requests.

The task search parses Go declarations, including tests, and ranks names, route literals, paths and identifiers. It returns locations and labels, omitting source bodies, comments and string values. File names and symbols are still project data. The search skips symlinks, hidden directories, vendored packages, nested modules and common build directories. It prioritizes matching folder and file names. Each scan covers up to 512 Go files, 8 MiB of source and 4,096 entries. Individual files have a 256 KiB limit. Results can include other build targets.

### Continue a large search

The CLI and `forest_context` support package scope and continuation. At the module root, try `forest context --task "add pagination to orders" --scope modules/order --budget 300`. In MCP, use `{"task":"add pagination to orders","scope":"modules/order","budget":300}`. The directory must be inside this module. Start a separate search at the root of a nested module.

A `next_cursor` on a task or recipe means more matches or source files remain. For a recipe, pass its original task and cursor to `forest context` or `forest_context` with no scope. Repeat the same query and scope with `--cursor`, or `cursor` in MCP. A page can be empty and still have a cursor. Search results are ranked within each scan. Restart after edits because the file order and declarations can change. Use a snapshot and `since` separately to track changes.

| Value in `partial` | How to continue |
| --- | --- |
| `matches`, `entries`, `files` or `bytes` | Follow `next_cursor`. A larger reply budget alone cannot extend a source scan. |
| `budget` | Follow the cursor if present. Increase the budget if no match fits. |
| `scope_required` or `path_length` | Narrow `--scope`. Each request reads at most 65,536 directory entries including prior pages. Shorten paths over 320 bytes. |
| `source_unavailable`, `parse` or `directory_read` | Check local permissions, file size and Go syntax. |
| `project_summary` | The initial layout summary was incomplete. Check the project tree directly. |

## Pick a pattern and check its version

```bash
forest recipe "strict JSON" --version checkout
forest api forest.StrictJSON --api-dir "$FOREST_SRC" --version checkout --budget 250
forest doctor --budget 300
forest test --agent
```

The CLI returns a `workflow` recommendation. For a known handler, edit in Go and run its tests. For a new resource, `generate` points to a dry run. A change spanning transactions or tenant boundaries favors `inspect` through the CLI or `forest_context` over MCP. Use the returned locations before requesting more context. The recommendation never grants execution or write access.

The recipe uses a local set of patterns. Try HTTP routes, modules, validation, authorization, CRUD, pagination, idempotency or transactions. The command does not send prompts to a model. A snippet uses placeholders for your functions. For a complete book service and tests, request `forest api forest.StrictJSON --api-dir "$FOREST_SRC" --version checkout --example`.

A v0.5.0 project gets guidance for that release. For example, the CLI suggests a module preview when resource generation is unavailable. Use the [version-specific API lookup](/docs/cli-deployment/api-lookup) for older editions. The `--forest-dir` option adds a local replacement to a new application's go.mod. Remove machine-specific paths before shipping. Use the same API edition as the target build.

## Interpret a short answer

`--budget` requests compact JSON and estimates one token per three UTF-8 bytes. This is a target for the result payload. Tokenizers, protocol overhead, output and model billing vary. A detailed task search and a recipe default to 500 estimated tokens. Other commands use their normal response unless a positive budget is given.

| Signal | What to do |
| --- | --- |
| `truncated: true` | Check `partial` first. A task page shows up to 12 matches. Continue with `next_cursor` when present. |
| `next_offset` | Continue API lookup with `--offset`. If the first signature did not fit, raise the budget. |
| A failed doctor check | Read the errors and fixes. Errors and credential diagnostics can exceed a small target. Counts cover the original findings. |
| `{"passed":12,"failed":0}` | Twelve named test events passed, including any subtests. An empty suite can report zero passes. |
| A test failure | The process exits unsuccessfully. Check `failures` for the test and a bounded log excerpt. Repeat without `--agent` for full diagnostics. |

Test execution includes race detection by default. Passing logs are discarded. Failure excerpts can contain data printed by your tests, so use synthetic fixtures. Use `--cover` for aggregate statement coverage. Refresh the managed summary after changing the layout with `forest context --agents`. Keep project-specific instructions outside its markers.

## Keep one MCP connection open

Start the following command through an [editor's MCP settings](/docs/cli-deployment/editor-mcp) in place of the larger profile when you only need project locations and recipes.

```bash
forest mcp serve --root "$PWD" --profile task
```

The task profile exposes `forest_context` and `forest_recipe`. Add `--allow-run` in a trusted workspace to expose `forest_test`. It does not permit generation, migration or deployment. Supplying trusted docs or API directories additionally enables their lookups.

For change tracking, send the first and last calls over one connection. Substitute the snapshot ID from the first call for `CURSOR` in the last. The recipe is optional when you need an implementation pattern. A snapshot ID belongs in `since`. A search position belongs in `cursor`.

| Tool | Arguments |
| --- | --- |
| `forest_context` | `{"project":".","task":"orders pagination","budget":400,"snapshot":true}` |
| `forest_recipe` | `{"task":"pagination","version":"checkout"}` |
| `forest_context` after editing | `{"project":".","since":"CURSOR","budget":150}` |

The optional `package` on `forest_test` takes `.` for the root package or a single local path beginning with `./`. The server rejects flags, wildcards, symlinks, nested modules and paths outside the selected project. A single-package pass does not cover callers in other packages. Omit `package` for the full module.

Keep the new snapshot cursor after each change check. The delta lists changed and removed paths. Even a small budget preserves every changed path. An unknown cursor means you need a fresh snapshot. A restarted server has no knowledge of prior cursors. In compact profiles `forest_test` uses the short report automatically. Request `{"agent":false}` for the regular output.

Continue with [measuring agent results](/docs/cli-deployment/coding-benchmark) to distinguish shorter tool responses from actual provider usage.
