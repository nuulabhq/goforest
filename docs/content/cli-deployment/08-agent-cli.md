# Build apps with an MCP agent

Connect a coding agent to the Forest CLI over standard input and output. Use the same generators as the terminal, run checks in a trusted workspace, and preview a release before enabling deployment.

## Connect a client

For a project-specific setup, follow the [Codex, Claude Code and Cursor instructions](/docs/cli-deployment/editor-mcp). The general workspace configuration below can serve several apps.

Forest v0.9.0 includes `mcp serve`. Build the CLI from a matching Forest checkout to keep the binary, guides and API catalog together.

```bash
make cli
./bin/forest mcp serve --help
mkdir -p "$HOME/forest-apps"
printf 'Binary %s/bin/forest\nWorkspace %s/forest-apps\n' "$PWD" "$HOME"
```

Use those two **absolute paths** in the configuration for your MCP client. For a client that reads `mcpServers` JSON, a development connection looks like this.

```json
{
  "mcpServers": {
    "forest": {
      "command": "/absolute/path/to/goforest/bin/forest",
      "args": ["mcp", "serve", "--root", "/absolute/path/to/forest-apps", "--read-only", "--api-dir", "/absolute/path/to/goforest", "--docs-dir", "/absolute/path/to/goforest/docs/content"]
    }
  }
}
```

For a TOML client using `mcp_servers`, the equivalent entry is below.

```toml
[mcp_servers.forest]
command = "/absolute/path/to/goforest/bin/forest"
args = ["mcp", "serve", "--root", "/absolute/path/to/forest-apps", "--read-only", "--api-dir", "/absolute/path/to/goforest", "--docs-dir", "/absolute/path/to/goforest/docs/content"]
```

Restart the connection and check the client's tool list for `forest_info`. The client launches the process and owns its input and output. A manually launched process will wait for protocol messages. No HTTP listener or API key is needed to generate an app.

To expose your application's own domain tools, follow [Build an MCP server](/docs/ai-workflows-mcp/mcp-server). That server runs separately from the local development tools.

## Choose the capabilities

Start with a dedicated workspace. A tool's `project` argument selects `.` for the root app or a single directory name such as `trails`. The server rejects absolute paths, nested project paths and symlinked project directories. It exposes typed operations instead of a general shell.

| Server options | Available actions |
| --- | --- |
| Default or `--read-only` | Inspect using `forest_context`, [`forest_doctor`](/docs/cli-deployment/doctor), `forest_info` and `forest_routes`. Preview changes using `forest_generate_plan`, `forest_deploy_plan` and `forest_deploy_workflow`. |
| `--docs-dir /path/to/docs/content` | Add `forest_docs_search` and `forest_docs_read`, including in read-only mode. |
| `--api-dir /path/to/goforest` | Add [`forest_api`](/docs/cli-deployment/api-lookup) for offline signature and test call lookup, including in read-only mode. |
| `--trajectdb` | Add [project-scoped trace and grade lookups](/docs/ai-workflows-mcp/trajectdb), including in read-only mode. |
| `--allow-write` | Also create a starter with `forest_new` and add files with `forest_generate`. A module can update `main.go`. |
| `--allow-run` | Also use `forest_tidy`, `forest_frontend`, `forest_build`, `forest_test` and `forest_commands`. Project code runs under your OS account. |
| `--allow-run --allow-database` | Also use `forest_database`. Only migration and seed subprocesses receive the server's `DATABASE_URL`. |
| Configured provider and target | Also check a rollout with `forest_deploy_status`, including in read-only mode. |
| `--allow-deploy` and a configured target | Add `forest_deploy_init` to save a workflow. An operator must also pin `--approved-revision` to enable `forest_deploy_apply`. These work independently of `--allow-run`. |

For an existing codebase, run `forest context --agents` locally to create or refresh the managed block in `AGENTS.md`. It preserves text outside the markers. All three project starters already contain setup instructions.

### Keep tool responses small

Use [the task profile](/docs/cli-deployment/task-context) for focused source locations and recipes. Use `--profile lookup` for context and enabled API and documentation tools. Switch to `--profile code` for routes, diagnostics and generation plans. In this profile `--allow-run` adds just build and test. Enable `--allow-write` separately for generators. Neither profile grants a capability on its own. Both use compact output. For the complete tool set use `--profile full` and add `--compact` if desired.

1. Call `forest_context` with `{"project":".","snapshot":true}`. Save the opaque `snapshot` cursor in the client.
2. After editing code, call `forest_context` with `{"project":".","since":"CURSOR"}` in the same session. Read `changed` and `removed`, then replace the cursor. An empty delta sets `unchanged`. Other summary fields on a delta have no meaning. Request a fresh snapshot after restarting or switching projects. Snapshots cover Go sources, `go.mod` and `go.sum`, excluding hidden, build and vendor directories. They stop at 2,048 files or 16 MiB.
3. Request `forest_api` by exact symbol first. Compact mode returns the declaration and version warning. Pass `"example":true` for an implementation. Compact routes omit the redundant table and preserve the structured array and truncation flag.

Omit `--allow-run` for projects you have not reviewed. The root selects a working directory. It cannot sandbox application code, tests, package scripts or database migrations. Keep production credentials away from development processes. Configure a separate connection for releases and require approval for the apply tool in your MCP client. The `confirm` field records intent from the caller. A model can supply it, so it cannot establish independent human approval.

## Inspect the app and preview a change

Both starters include an `AGENTS.md` file with the commands, files and setup steps for the options you chose. Existing projects can use the following commands without regenerating anything. From the application directory, try a module name that does not exist yet.

```bash
forest context --json
forest doctor --json
forest g module permits --dry-run
```

The context reports the module, Go directive, declared Forest version, detected features, module directories, known files and suggested commands. It reads selected source files without starting the app. A local replacement sets `forest_replaced` without exposing its destination. Check `go.work` and any replacements before assuming that the required version is the one being built. The inspection is bounded and heuristic. A module directory can exist without being registered.

For an existing service, inspect `internal_packages` in `forest_context` and request `forest_routes` with `{"project":"."}`. Its `routes` array lists literal registrations, including handler names where available. The `output` field retains the text table. If `truncated` is true, inspect a narrower directory using `forest routes --dir internal/shop --json` in the terminal.

On a trusted connection with `--allow-run`, call `forest_test` with `{"project":".","cover":true}` to see aggregate statement coverage with the race detector enabled. The server runs Go commands with `GOWORK=off`. When testing a local checkout, use a project-level `replace` in a disposable app and verify the effective source with `GOWORK=off go list -m github.com/nuulabhq/goforest`.

For a client connected with `--read-only`, use `forest_context` with `{"project":"."}`, then `forest_generate_plan` with `{"project":".","kind":"module","name":"permits"}`. The plan lists new paths under `files`. A registration value of `automatic` means a write would also update `main.go`. A `manual` result includes a warning. The preview creates no files and reserves no paths. Check the result again if the project changes. To apply, use the same arguments with `forest_generate` on a write-enabled connection.

## Look up the matching local guides

Point the agent at the documentation directory of a trusted Forest checkout for your application version. From the framework root, use this as the client's launch command, substituting absolute paths in the actual client settings.

```bash
./bin/forest mcp serve --root /absolute/path/to/app --read-only \
  --docs-dir "$PWD/docs/content" --api-dir "$PWD"
```

1. Call `forest_docs_search` with `{"query":"pagination","limit":3}`. Each match contains a title, slug, excerpt and offset.
2. Send the matching `slug` and `offset` to `forest_docs_read`. Omit the offset to read from the beginning. Follow `next_offset` for more text. Positions count Unicode characters.
3. Compare the examples with the project's dependencies and tests. The server indexes a snapshot of the selected guides at startup. Restart it after changing checkouts. Label a trusted tagged guide directory with `--docs-version v0.9.0`. The default label is `checkout`. The operator must supply matching files. For hosted queries, select `?version=checkout` or a tagged release, then use `&compact=1` on search, `&section=heading-id` on guide reads or `&symbol=New` on the Forest reference. Pass the returned revision on subsequent pages.

The search defaults to five results and permits up to 20. A read defaults to 8,000 characters and permits up to 20,000. Only guides indexed at startup are available. The hosted site also offers `/llms.txt` and `/llms-full.txt` with an optional `?version=` from the release archive.

For a symbol in the guide, call `forest_api` with `{"query":"forest.New"}`. Build [release snapshots](/docs/cli-deployment/api-lookup) before starting the server for a tagged app. Run `forest_doctor` with `{"project":".","strict":true}` before and after an edit. Check the returned `ok` and `diagnostics` fields even when the tool call succeeds.

## Create and test an application

For this trusted exercise, replace `--read-only` with `--allow-write --allow-run` on the full profile, restart the connection and ask your agent to do the following.

> Create a Forest app named trails with a Vue frontend, SQLite and Docker. Add a permits module and a report command. Build the frontend, compile the API, run tests and show me the registered files. Stop before any database or deployment changes.

The agent can send these arguments to `forest_new`. It uses the [scripted starter options](/docs/cli-deployment/starter-options), so no wizard reads from the protocol stream.

```json
{
  "name": "trails",
  "module": "example.org/team/trails",
  "frontend": "vue",
  "database": "sqlite",
  "orm": "forest",
  "docker": true
}
```

Call the tools below in order. A successful tool returns `output` and, for long output, `truncated`. The server keeps up to 64 KiB per command. Check the tool's error flag before moving on.

| Tool | Arguments | What to verify |
| --- | --- | --- |
| `forest_generate` | `{"project":"trails","kind":"module","name":"permits"}` | Look for `REGISTER main.go`. A custom bootstrap may require [manual registration](/docs/cli-deployment/generate-a-feature). |
| `forest_generate` | `{"project":"trails","kind":"command","name":"report"}` | The generated file is `command_report_cmd.go`. |
| `forest_routes` | `{"project":"trails"}` | Check the controller filenames. Route discovery reads source code before global prefixes are applied. |
| `forest_tidy` | `{"project":"trails"}` | Resolve dependencies and update `go.mod` and `go.sum`. |
| `forest_frontend` | `{"project":"trails"}` | Run `pnpm install` and `pnpm build` in `web/` for Vue, React or Noxid. Install pnpm on the server's PATH first. Skip this step for HTML and API-only apps. |
| `forest_build` | `{"project":"trails"}` | Compile the Go entry point and its embedded assets. The build check discards the binary. |
| `forest_test` | `{"project":"trails"}` | Run Go tests with the race detector. Set `"race":false` if your toolchain lacks race support. |
| `forest_commands` | `{"project":"trails","name":"report","args":["--name","Cedar"]}` | Look for `report: Cedar`. Omit the name and arguments to list commands. |

For [Noxid](/docs/cli-deployment/starter-options#build-a-noxid-app), launch the v0.9.0 CLI as the MCP server. Supply `"frontend": "noxid"` to `forest_new`. Put `noxid` on the server's `PATH` or set `NOXID_BIN` or `NOXID_DIR` in the server environment before connecting. The operator chooses the trusted compiler. The agent needs `--allow-write` to create the project and `--allow-run` to build it with `forest_frontend`.

If a generator reports an existing file, inspect that project before proceeding. Use your coding client's normal editor for the implementation inside the generated files. The MCP connection has no arbitrary file editor, Git push or long-running development server. To run the result interactively, open the app directory and use `forest dev`.

## Prepare a local database

Enable `--allow-run --allow-database` only for trusted project code. For SQLite the default file is `forest.db` in the selected project. To use another file, PostgreSQL or MySQL, configure `DATABASE_URL` in the server's environment through your client. Keep it out of tool arguments.

Start with `forest_database` and `{"project":"trails","action":"status"}`. Forest v0.6.0 inspects history without creating it. Apps pinned to v0.5.0 may initialize the history table even during inspection. Review the [migration and seed behavior](/docs/cli-deployment/database-commands) before approving either of the following calls individually.

```json
{"project":"trails","action":"up","confirm":true}
```

```json
{"project":"trails","action":"seed","confirm":true}
```

## Plan a release

Anyone using the server can request an offline plan. Call `forest_deploy_plan` with the following example arguments. Replace the example revision with the actual pushed commit before deploying.

```json
{
  "target": {"provider":"render","service":"srv-trails"},
  "revision": "0123456789abcdef0123456789abcdef01234567"
}
```

For a GitHub Actions preview, call `forest_deploy_workflow` with `{"target":{"provider":"render","service":"srv-trails"},"branch":"main"}`. This returns YAML. Review it and follow [automatic deployment on push](/docs/cli-deployment/cloud-deployments#deploy-automatically-on-push) to configure the workflow.

With the pinned release connection below, omit `target` from the preview. To save that workflow after review, call `forest_deploy_init` with `{"project":"trails","branch":"main","confirm":true}`. Forest writes a new file in the app's `.github/workflows/` directory and refuses to overwrite an existing one. The Better Stack workflow requires a pinned GHCR repository. Your Git client controls the commit and push.

## Restrict an agent to one deployment target

For a release connection, choose one set of arguments below. Replace the example IDs, namespace and image repository. Configure the [provider credentials](/docs/cli-deployment/cloud-deployments) in the server process's environment. Keep the project workspace separate from `kubectl` and its kubeconfig.

```bash
forest mcp serve --root /work/releases --provider railway \
  --service SERVICE_ID --environment ENVIRONMENT_ID --allow-deploy --approved-revision "$REVIEWED_SHA"

forest mcp serve --root /work/releases --provider render \
  --service srv-trails --allow-deploy --approved-revision "$REVIEWED_SHA"

forest mcp serve --root /work/releases --provider betterstack \
  --service trails --namespace staging --container web \
  --image ghcr.io/your-team/trails --allow-deploy --approved-revision "$REVIEWED_IMAGE"
```

Set `REVIEWED_SHA` to a reviewed full commit or `REVIEWED_IMAGE` to the full reviewed image digest in the operator-controlled launch environment. The tool can submit it only once per process, including on timeout. Remove the approval from persistent configuration after use. Restarting with the same approval enables another attempt. For monitoring, omit both deployment flags and use `--read-only`. For Better Stack, use a dedicated kubeconfig with access limited to the selected Deployment. A rollout requires a published image such as `ghcr.io/your-team/trails@sha256:` followed by its 64-digit digest.

1. Call `forest_deploy_plan` with only `revision`. Verify the configured target and revision returned by the server.
2. After approval, call `forest_deploy_apply` once with the same revision and `"confirm":true`. The agent cannot change the configured service through this tool.
3. Pass the returned `id` to `forest_deploy_status`, for example `{"id":"dep-abc"}`. Repeat the status check while the result is `pending`. A `live` result means the provider reports a successful rollout. Verify `/ready` and one application endpoint.
4. If a request times out or returns no ID, inspect the provider dashboard before submitting again. Check provider logs on failure. Retrying an apply call can start another deployment.

## Manage plugin source

The v0.9.0 CLI’s full profile includes [plugin discovery, previews and diagnostics](/docs/batteries-ecosystem/plugin-clients#give-an-agent-the-minimum-context). Start with `forest_plugin_search` and fetch one contract with `forest_plugin_inspect`. Use `forest_plugin_scan` to check a release and `forest_package_scan` for a local source tree. Follow [Scan plugins and packages](/docs/batteries-ecosystem/plugin-security) to enforce reviewed pins. Keep the server read-only for research. The operator controls external registry and trust settings. Applying a preview never runs Go tests or SQL.
