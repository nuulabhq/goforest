# Connect a plugin to a frontend

Use a visitor lookup in a browser, a server-rendered page or a native framework adapter. A client only needs the public contracts and the host API address.

## Choose the contract

Start with the [trails plugin](/docs/batteries-ecosystem/plugins). The host owns the location of its API and the credentials for the signed-in visitor. Give the frontend a copy of the generated files below. Keep the Go package, migration history, environment and server manifest on the server.

| Generated file | What it describes | Example base URL |
| --- | --- | --- |
| `sdk/actions.json` | Explicitly exported action names, POST paths, fields and permission requirements | `/api` |
| `sdk/actions.ts` | The same contract as a TypeScript literal named `plugin` | `/api` |
| `sdk/forest.schema.json` | Public data models, keys, allowed fields and relations | `/api/plugins/acme/trails` |
| `sdk/forest.generated.ts` | The data contract as a TypeScript literal named `schema` | `/api/plugins/acme/trails` |

The examples assume the host uses the starter's global `/api` prefix. Use an absolute, trusted URL on the server. The model SDK appends its own REST or GraphQL paths. It requires the host to mount `DatabaseModule`. The action client works without a database.

## Call a typed action

Use the TypeScript SDK from Forest v0.9.0. Run the following command from the frontend project and copy the descriptor as shown in [the registry guide](/docs/batteries-ecosystem/plugin-registry#call-the-action-from-a-frontend).

```bash
pnpm add https://github.com/nuulabhq/goforest/releases/download/v0.9.0/forest-sdk-0.1.0-dev.1.tgz
```

```ts
import { createPlugin } from '@forest/sdk/plugins'
import { plugin } from './sdk/actions'

const trails = createPlugin(plugin, { baseURL: '/api' })
const controller = new AbortController()
const result = await trails.lookup({ name: 'Timber' }, { signal: controller.signal })
console.log(result.message) // Hello, Timber!
```

If the app already owns a [universal SDK client](/docs/sdks/universal-sdk) with the same base URL, use `const trails = forest.plugin(plugin)`. That handle shares authentication and is cancelled when the active account changes. Bind a new handle after the change. Create a fresh client per server request.

The standalone client can accept a token callback and a custom fetch implementation. It omits credentials by default and rejects redirects. An unsuccessful HTTP response raises a Forest error with a status. Invalid field shapes raise a type error. A request can fail after the server commits a write, so the client never automatically retries an action.

## Implement an adapter without a UI dependency

A framework such as Noxid can check `actions.json` while compiling the app. Validate `schema_version` first. Version 1 uses a map keyed by action name. Read the path from the selected action and restrict it to the declared plugin namespace. Bind to the trusted origin supplied by the host.

```json
{
  "schema_version": 1,
  "id": "acme/trails",
  "version": "v0.1.0",
  "actions": {
    "lookup": {
      "description": "Return a greeting for a visitor by name.",
      "method": "POST",
      "path": "/plugins/acme/trails/lookup",
      "input": { "name": { "type": "string" } },
      "output": { "message": { "type": "string" } },
      "read_only": true
    }
  }
}
```

Send a single JSON record with `Content-Type: application/json`. The example receives `{"message":"Hello, Timber!"}`. Version 1 supports string, boolean, finite number and JavaScript-safe integer fields. Omit optional keys when absent. Null, unknown keys and nested values are invalid. Carry large identifiers as strings. Requests and responses have a 1 MiB limit.

Only actions marked `read_only` are candidates for a reactive read. Cancel obsolete work when a component unmounts. Scope caches to the current user, tenant, plugin version and input. Mutations need explicit user actions. Treat `permission` and `approval` as information for the UI. The host checks them again on every call.

For relational data, use the [model client](/docs/sdks/universal-sdk) with `forest.schema.json`. A list response contains `items` plus pagination metadata. Keep the metadata when implementing pagination. Honor the contract's allowed read and write fields and let the server enforce its access policies.

## Give an agent the minimum context

The full [CLI MCP profile](/docs/cli-deployment/agent-cli) offers these development tools. They manage source files independently of the application's own registered MCP actions.

| Tool | Use |
| --- | --- |
| `forest_plugin_search` | Search compact summaries by feature or name |
| `forest_plugin_inspect` | Retrieve one manifest, scan and digest without loading the plugin |
| `forest_plugin_scan` | Scan a catalog `ref`, an author project or managed sources with `installed: true` |
| `forest_package_scan` | Scan the local Go or JavaScript source in a workspace project |
| `forest_plugin_new` | Preview files, or create a plugin when writes are enabled |
| `forest_plugin_plan` | Review installation, update or removal, including SQL and requested access |
| `forest_plugin_apply` | Apply the exact reviewed digest with write access |
| `forest_plugin_doctor` | Check generated files or installed versions |

The [scan tools](/docs/batteries-ecosystem/plugin-security) are read-only. They never run tests or send dependency metadata to advisory services. The server reloads trust pins on each plan and apply so operators can revoke a release during a session.

Start with `forest mcp serve --root "$LAB" --read-only`. With `--allow-write`, the operator can permit scaffolding and applying reviewed changes. To use external releases, set `--plugin-registry` and pin the approved versions with `--plugin-trust` using the [registry guide](/docs/batteries-ecosystem/plugin-registry). An agent cannot choose an arbitrary registry URL or supply a trust file. Review the actual source before adding a pin. A matching plan digest prevents stale edits and never replaces review.

Start the server with the v0.9.0 CLI for published modules. When developing against a local SDK, the operator can add `--plugin-sdk-dir /path/to/goforest`. This supplies a local Go module replacement for new plugins and includes the path in host installation previews for projects without a replacement.

```bash
forest mcp serve --root "$LAB" --allow-write
```

A local replacement already configured by the project takes precedence. Verify it points to the intended checkout before running tests. Use the same project directory for planning and applying. A digest from one application cannot authorize a change in another.
