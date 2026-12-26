# Give an agent just the context it needs

Find a route, its service and its tests without loading the whole application into a prompt. These commands are available in the v0.6.1 CLI and the development build. Existing applications can keep their published Forest dependency.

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

The task search parses Go declarations, including tests, and ranks names, route literals, paths and identifiers. It returns locations and labels, omitting source bodies, comments and string values. File names and symbols are still project data. The search skips symlinks, hidden directories, vendored packages, nested modules and common build directories. It inspects up to 512 Go files, 8 MiB of source and 4,096 directory entries. Individual files have a 256 KiB limit. Results may include code for other build targets. If a lookup is empty, search for a type name or part of the route.

## Pick a pattern and check its version

```bash
forest recipe "strict JSON" --version checkout
forest api forest.StrictJSON --api-dir "$FOREST_SRC" --version checkout --budget 250
forest doctor --budget 300
forest test --agent
```

The recipe uses a local set of patterns. Try HTTP routes, modules, validation, authorization, CRUD, pagination, idempotency or transactions. The command does not send prompts to a model. A snippet uses placeholders for your functions. For a complete book service and tests, request `forest api forest.StrictJSON --api-dir "$FOREST_SRC" --version checkout --example`.

A v0.5.0 project gets guidance for that release. For example, the CLI suggests a module preview when resource generation is unavailable. Use the [version-specific API lookup](/docs/cli-deployment/api-lookup) for older editions. The `--forest-dir` option adds a local replacement to a new application's go.mod. Remove machine-specific paths before shipping. Use the same API edition as the target build.

## Interpret a short answer

`--budget` requests compact JSON and estimates one token per three UTF-8 bytes. This is a target for the result payload. Tokenizers, protocol overhead, output and model billing vary. A task search and a recipe default to 500 estimated tokens. Other commands use their normal response unless a positive budget is given.

| Signal | What to do |
| --- | --- |
| `truncated: true` | Raise the budget, narrow the task or inspect the indicated file. Task searches show at most 12 matches. |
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

Send the first two calls over one connection. For the last call substitute the actual cursor returned by the first.

| Tool | Arguments |
| --- | --- |
| `forest_context` | `{"project":".","task":"orders pagination","budget":400,"snapshot":true}` |
| `forest_recipe` | `{"task":"pagination","version":"checkout"}` |
| `forest_context` after editing | `{"project":".","since":"CURSOR","budget":150}` |

Keep the new snapshot cursor after each change check. The delta lists changed and removed paths. Even a small budget preserves every changed path. An unknown cursor means you need a fresh snapshot. A restarted server has no knowledge of prior cursors. In compact profiles `forest_test` uses the short report automatically. Request `{"agent":false}` for the regular output.

Continue with [measuring agent results](/docs/cli-deployment/coding-benchmark) to distinguish shorter tool responses from actual provider usage.
