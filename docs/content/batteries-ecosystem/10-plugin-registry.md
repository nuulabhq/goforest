# Publish and install plugins

Publish a local release of the trails plugin, inspect exactly what will run in a second application and pin the reviewed source before making the first request.

## Explore the bundled plugins

Use the [Forest v0.8.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli). These examples work offline without a registry server.

```bash
forest plugin search
forest plugin search mcp --json
forest plugin inspect forest/greeting --source
```

| Example | What to inspect |
| --- | --- |
| `forest/greeting` | The same lookup compiled for REST, TypeScript, AI and MCP |
| `forest/collections` | Two related models, SQL migrations, access rules and generated endpoints |
| `forest/dispatch` | Signed webhook delivery, a command, a job and a workflow |

Use `--from ./trails` instead of a registry reference to inspect local source as you develop. For example, `forest plugin inspect --from ./trails --source` shows the manifest, distributed files and Go module requirements. Reviewing a package this way does not run its code. Running `forest plugin test` does, so review unfamiliar source first.

## Publish to a static directory

Continue from [Build a Forest plugin](/docs/batteries-ecosystem/plugins) with `LAB` containing your `trails` project. From that directory, check the generated files and publish version `v0.1.0`.

```bash
cd "$LAB"
export REGISTRY="$LAB/catalog"
forest plugin doctor trails
forest plugin scan --from trails --strict
forest plugin publish trails --registry "$REGISTRY" --dry-run
forest plugin publish trails --registry "$REGISTRY"
forest plugin search trails --registry "$REGISTRY"
forest plugin inspect acme/trails@v0.1.0 --registry "$REGISTRY" --source
```

The registry contains `index.json` and one `<sha256>.json` file per distinct bundle. The index lists names, versions, descriptions, features, minimum Forest versions and digests. Each bundle contains the distributed source and manifest. Publishing a second time with the same ID and version fails. Make a new version for changes.

Forest packages up to 128 UTF-8 source files, with a 1 MiB limit per file and a 2 MiB total. The file list includes root Go sources and tests, module metadata, the plugin manifest, README, license, blueprint, generated SDK files and migrations. Keep the Go implementation in a single `plugin` package. The CLI omits local Forest replacements and environment files. Forest blocks common credential markers. Inspect every file for secrets the scanner could miss.

To operate a shared catalog, host these files on a static HTTPS origin. Upload new bundles first and replace the index last. The reader uses public HTTPS on port 443, refuses redirects and downloads an individual release only when requested. The publisher writes locally. Control write access and review changes before deploying the directory.

```bash
forest plugin export --registry "$LAB/official-examples"
forest plugin search --registry "$LAB/official-examples"
```

This makes a portable copy of the bundled examples. Downloaded or exported copies follow the same trust process as any external plugin.

## Review the plan and pin the source

For an existing app on an earlier release, [upgrade the CLI and the application](/docs/upgrading#v080-plugins-and-http-engines) first. For a new project, use the same CLI as the plugin author. The SQLite option with `--orm sql` gives this application a `*sql.DB` for the optional [database module](/docs/batteries-ecosystem/plugins#generate-a-database-and-its-endpoints).

```bash
cd "$LAB"
forest new camp --module example.org/camp --database sqlite --orm sql
cd camp
forest plugin add acme/trails@v0.1.0 --registry "$REGISTRY" --dry-run
```

Review `changes`, `dependencies`, required environment names, action permissions and `migration_sql`. Inspect all the source, including initialization code, tests and any imports. Compiling an in-process plugin gives it the application's privileges. Its declared permissions control action dispatch. They cannot prevent arbitrary Go code from opening files or making network calls.

Copy `entry.sha256` from the reviewed release and `digest` from the preview. These values cover different things. The first identifies the exact bundle. The second identifies the proposed edits against this app. Use both when the reviewed app state matters.

```bash
RELEASE_SHA='paste-the-reviewed-release-sha256'
PLAN_DIGEST='paste-the-reviewed-plan-digest'
forest plugin add acme/trails@v0.1.0 --registry "$REGISTRY" \
  --sha256 "$RELEASE_SHA" --digest "$PLAN_DIGEST"
forest plugin list
forest plugin doctor
go mod tidy
go test ./...
go run .
```

A community install requires a source pin or a plan digest. An external release with `review` findings also needs an exact `--trust` entry. A `block` stops installation regardless of pins. Follow [Scan plugins and packages](/docs/batteries-ecosystem/plugin-security) to verify installed source against an approved release. If either check fails, inspect the latest source and regenerate the plan before deciding whether to proceed.

In a second terminal, call the starter's HTTP endpoint.

```bash
curl -sS -H 'Content-Type: application/json' \
  -d '{"name":"Timber"}' http://localhost:8080/api/plugins/acme/trails/lookup
# {"message":"Hello, Timber!"}
```

The installer places the source under `internal/forestplugins/acme/trails/`. It adds the generated module list to the app, merges direct Go requirements when needed and writes `forest.plugins.lock.json`. The lock includes both the original release hash and a hash of the installed source because the host owns `go.mod` and `go.sum`. Commit the reviewed source, registration, dependency files and lock together.

## Call the action from a frontend

From a frontend project with Node 24 or later and pnpm, install the TypeScript SDK from the Forest v0.8.0 release and copy the generated action descriptor into the project's `sdk` directory.

```bash
pnpm add https://github.com/nuulabhq/goforest/releases/download/v0.8.0/forest-sdk-0.1.0-dev.1.tgz
mkdir -p sdk
cp "$LAB/camp/internal/forestplugins/acme/trails/sdk/actions.ts" sdk/
```

Serve the frontend on the same origin or proxy `/api` to the running app. The browser sends one POST. The client validates input and output against the descriptor and does not automatically retry an action.

```ts
import { createPlugin } from "@forest/sdk/plugins"
import { plugin } from "./sdk/actions"

const trails = createPlugin(plugin, { baseURL: "/api" })
const { message } = await trails.lookup({ name: "Timber" })
console.log(message) // Hello, Timber!
```

On a server, pass an absolute trusted API base URL. If you already have an [SDK client](/docs/sdks/universal-sdk) configured with this prefix and session, call `forest.plugin(plugin)` to bind its transport and session to the descriptor. Obtain a new binding after switching accounts. For other frontend adapters, use `sdk/actions.json` for named actions and `sdk/forest.schema.json` for database models and relations. Keep the full backend manifest on the server.

## Choose what the host exposes

Automatic registration mounts the action module. It leaves database migration, role selection, AI registries, MCP servers and worker startup to the application. To provide custom authorization and approval, add `--manual` to **both** the preview and installation in a fresh app. This makes the host responsible for mounting the action module too.

Import the installed package as `trails "example.org/camp/internal/forestplugins/acme/trails"`. In the starter's `run` function, build the module before constructing the app. Here `authorize` and `approve` are your host's [policy callbacks](/docs/batteries-ecosystem/plugins#require-approval-for-writes), `agents` is a `*tools.Registry` and `server` is a `*mcp.Server`.

```go
p, err := trails.New(plugin.Options{Authorize: authorize, Approve: approve})
if err != nil {
	return err
}
actions, err := p.Module()
if err != nil {
	return err
}
if err := p.RegisterAI(agents); err != nil {
	return err
}
if err := p.RegisterMCP(server); err != nil {
	return err
}
```

Add `actions` to the starter's module list once. Omit either registration if the corresponding tools should stay private. Each registration exposes only actions selected for that interface in the manifest. A module installed in one app has no effect on the development CLI's own MCP tools.

To keep an implementation in a separate service, load a reviewed manifest with `plugin.Load` and call `p.BindMCP(client)` with a host-managed [MCP client](/docs/ai-workflows-mcp/mcp-client). The client must provide the declared MCP tool names, including `acme__trails__lookup`. Bind other actions separately. Close the connection on shutdown and restrict the service's account, network access and credentials independently.

## Record a reviewed release

| Tier | Where the decision comes from |
| --- | --- |
| `official` | The examples built into the selected Forest CLI |
| `verified` | The exact ID, version and SHA-256 in the consumer's trust file |
| `community` | A release without a matching local review |

A registry cannot grant itself verified status. Keep the trust file under your own review process. Save the release hash verified earlier in a file outside the downloaded registry.

```bash
printf '{"acme/trails@v0.1.0":"%s"}\n' "$RELEASE_SHA" > "$LAB/reviewed.json"
forest plugin search trails --registry "$REGISTRY" --trust "$LAB/reviewed.json"
```

The matching release now reports `verified`. This records your review of those bytes. A hash from the same untrusted registry cannot establish the publisher's identity.

## Upgrade or remove a plugin

For the next release change the plugin's `version` to `v0.2.0` in `$LAB/trails/forest.plugin.json`. Regenerate any contracts that include the version. Stop the running app and return to its root before reviewing the upgrade.

```bash
cd "$LAB/camp"
forest plugin sync ../trails --dry-run
forest plugin sync ../trails
forest plugin test ../trails
forest plugin publish ../trails --registry "$REGISTRY"
forest plugin inspect acme/trails@v0.2.0 --registry "$REGISTRY" --source
forest plugin update acme/trails@v0.2.0 --registry "$REGISTRY" --dry-run
```

Check any new permissions, dependencies and migrations. Repeat the update with `--sha256` set to the new source hash and `--digest` set to the new plan, omitting `--dry-run`. Refresh any copied client descriptors and run the application tests. Updates require a newer plugin version and a compatible Forest release in the same major series. An edit to an already installed SQL migration blocks the upgrade.

```bash
forest plugin remove acme/trails --dry-run
forest plugin remove acme/trails
go mod tidy
go test ./...
```

Remove any manual imports and tool registrations as part of the change. Removal leaves tables and data in place. If `doctor` reports drift, inspect the diff and restore the reviewed files before proceeding. Make durable changes in the plugin project and release a new version.

## Serve a catalog and report test results

An organization can run the read-only HTTP server when it needs download counts. To try this with the code you wrote, publish to a fresh directory with `--test`. This option compiles a temporary copy of the scanned release offline and records a passing publisher result for its digest. For container isolation add a pinned local `--sandbox-image` as described in [the security guide](/docs/batteries-ecosystem/plugin-security#isolate-tests-and-runtime-access).

```bash
cd "$LAB"
forest plugin publish trails --registry "$LAB/tested-catalog" --test
forest plugin serve --registry "$LAB/tested-catalog" --addr 127.0.0.1:8787
```

Open `http://127.0.0.1:8787/index.json` to find a release, then request its digest followed by `.json`. The server records aggregate downloads in `/stats.json`. A missing publisher test result means no result was reported. It does not imply that tests failed or that the publisher is trusted. Keep the directory writable. If saving a count fails, downloads remain available and the stats endpoint returns 503 until the service restarts. Put the read endpoint behind HTTPS for remote use.

The [live directory](/docs/batteries-ecosystem/plugin-registry) uses the CLI's bundled examples. To serve the same static files from the docs host, deploy the built site with its `/plugins` assets. Static hosting provides the release index and bundles. Only the optional registry service counts downloads.
