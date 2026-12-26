# Connect Codex, Claude Code or Cursor

Give your coding assistant read-only access to a single Go project, versioned Forest signatures and local guides. First verify which library the project uses. Then ask for one relevant change and review the plan.

## Prepare a project connection

The **v0.7.0 CLI** provides `mcp serve`. The **application's dependency** determines which APIs you can use. You can use it with an app on v0.5.0 even though that release's own CLI predates the MCP server.

From a trusted Forest checkout with its Git tags, build the CLI and the local API catalog.

```bash
make cli
(cd docs && go run ./scripts/catalog.go)
./bin/forest mcp serve --help
pwd
```

Substitute two absolute paths throughout this page.

| Example path | Replace it with |
| --- | --- |
| `/work/goforest` | The Forest checkout you just built, containing `bin/forest` and `docs/content` |
| `/work/my-app` | Your application's directory containing `go.mod` |

Use the paths **on the machine running the client**. In a remote development container, build the executable in the container and choose paths inside it. Keep machine-specific configuration local. The client starts the process and talks to it over standard input and output. You can leave port 8080 free.

## Codex

For a trusted project, merge this table into `.codex/config.toml` in the application directory. If a `forest` entry already exists, edit it in place. See the [Codex MCP configuration guide](https://developers.openai.com/codex/mcp/).

```toml
[mcp_servers.forest]
command = "/work/goforest/bin/forest"
args = [
  "mcp", "serve", "--root", "/work/my-app",
  "--read-only", "--profile", "lookup",
  "--api-dir", "/work/goforest",
  "--docs-dir", "/work/goforest/docs/content"
]
```

Start a fresh Codex session in the project. Open `/mcp` in the CLI to inspect the connection. Check project trust if a project-level configuration is missing.

## Claude Code

Run this command from your application directory. Local scope keeps this registration specific to you and this project. The `--` separates Claude's options from the command it starts. See the [Claude Code MCP guide](https://code.claude.com/docs/en/mcp).

```bash
claude mcp add --transport stdio --scope local forest -- \
  /work/goforest/bin/forest mcp serve --root /work/my-app \
  --read-only --profile lookup \
  --api-dir /work/goforest --docs-dir /work/goforest/docs/content
claude mcp get forest
```

If a path contains spaces, put double quotes around that complete path. Check the connection status reported by `claude mcp get forest` before asking for code.

## Cursor

For a local editor session, merge the `forest` entry into the project's `.cursor/mcp.json`. Keep any other servers you already have. See the [Cursor MCP configuration guide](https://cursor.com/docs/context/mcp).

```json
{
  "mcpServers": {
    "forest": {
      "type": "stdio",
      "command": "/work/goforest/bin/forest",
      "args": [
        "mcp", "serve", "--root", "/work/my-app",
        "--read-only", "--profile", "lookup",
        "--api-dir", "/work/goforest",
        "--docs-dir", "/work/goforest/docs/content"
      ]
    }
  }
}
```

Enable the connection in the editor and check the available tools. Other local stdio clients can use the same command and argument list in their own configuration format.

## Verify the first call

Try this prompt in the application directory.

> Use the Forest MCP server to inspect project `.` and identify the declared Forest version. Look up `forest.New` for that version. Show just the import path, signature and any version warning. Do not edit files or run the app.

The client may prefix each tool name with the connection name. Look for these calls in order.

| Tool | Arguments | What to check |
| --- | --- | --- |
| `forest_context` | `{"project":"."}` | The module path belongs to your application. Check for a local replacement. |
| `forest_api` | `{"project":".","query":"forest.New","example":false}` | A normal v0.7.0 dependency should return version `v0.7.0`, provenance `tag-snapshot` and `func New(rootModules []*Module, opts ...Option) *App`. |
| `forest_docs_search` | `{"query":"pagination","limit":2}` | The results come from the selected guide directory. These examples use the checkout's guides. |

For a Go workspace or local replacement, confirm the source in a trusted application with `go list -m github.com/nuulabhq/goforest`. Pass an explicit `"version":"checkout"` only if the application uses the same source you supplied to `--api-dir`. For a pinned release, supply its exact tag. A version warning is a reason to check the dependency before editing. [Compare a tag and the checkout](/docs/cli-deployment/api-lookup#compare-a-release-with-a-checkout).

## Keep the conversation focused

Ask the assistant to find the handler and tests for one task, for example `forest_context` with `{"project":".","task":"add pagination to orders","budget":500}`. If that returns several possibilities, request one matching signature or one guide section. In a persistent connection you can also [request only changes since the last snapshot](/docs/cli-deployment/agent-cli#keep-tool-responses-small).

| Symptom | What to check |
| --- | --- |
| The process exits with an unknown command | Run the exact absolute executable with `mcp serve --help`. An older CLI may still be on your PATH. |
| A client cannot find the release index | Fetch the appropriate tags, rebuild the catalog and restart the connection. Check the paths passed to `--api-dir` and `--docs-dir`. |
| The server waits silently in a terminal | A stdio server waits for a client to initialize the protocol. Let the client launch it. |
| `forest_test`, `forest_generate` and deployments are absent | This is the expected lookup profile. Use the [capability guide](/docs/cli-deployment/agent-cli#choose-the-capabilities) to add only the operations you need. |

These settings restrict the **Forest MCP server**. An editor may separately have shell or file permissions. Review those settings too. Leave out credentials and use a dedicated project directory.
