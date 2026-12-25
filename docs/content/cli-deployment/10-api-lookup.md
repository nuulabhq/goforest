# Look up the exact Forest API

Check a symbol against the version your application declares. For common MCP, HTTP and AI tasks, get the signature, a complete implementation and a runnable test in one lookup.

## Check the signature before editing

Install the [v0.6.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli). In an application that has already downloaded its dependencies, try a package function, a method and a phrase.

```bash
forest api ai.GenerateText
forest api forest.App.ListenContext --json
forest api 'tool approval' --limit 3
```

The CLI reads the Forest requirement in `go.mod` and looks for that exact version in the local Go module cache. Lookup runs offline and does not execute application code. From the Forest framework root, the default is the current source tree.

Start with `version` and `provenance`. Then check `results[].import_path` and `signature` before generating a call. Open `source` for the declaration. An optional `example` comes from a test and may refer to variables created earlier in that test. Use `next_offset` as `--offset` to continue a search. Pages default to five matches and allow up to ten.

## Get a working implementation in one call

Run `forest api mcp.AddTool` from a Forest v0.6.0 application. After the declaration, look for two files. The first defines a typed distance lookup, marks it read-only and serves it over stdio. The second uses an in-memory client to check discovery, annotations, a successful call and the error for an unknown trail.

| Exact lookup | Complete implementation |
| --- | --- |
| `forest api mcp.AddTool` | A [typed MCP server](/docs/ai-workflows-mcp/mcp-server) and client test |
| `forest api forest.New` | A service, injected controller, HTTP module and request test covering OpenAPI |
| `forest api ai.GenerateText` | A local tool and scripted model with a test that counts tool calls |
| `forest api forest.StrictJSON` or `forest api forest.Paginate` | A [book collection with strict decoding and pagination](/docs/http-controllers/resource-handlers) tested in memory. Requires Forest v0.6.0 or later. |
| `forest api forest.HandleJSON` or `forest api forest.HeaderGuard` | A print quote endpoint with header authentication and [JSON validation](/docs/http-controllers/validation). Requires Forest v0.6.0 or later. |
| `forest api auth.TenantGuard` or `forest api forest.TenantSession` | A studio membership check for a Forest route and a `net/http` handler. Requires Forest v0.6.0 or later. |

If you only know the task, try `forest api 'typed MCP tool' --example` or `forest api mcp --example --limit 1`. Broad searches normally return declarations and short call sites. Use `--example=false` to omit the complete files on an exact lookup.

### Exercise the HTTP examples in a checkout

Run the lookups and their bundled request tests from the Forest framework root. The tests use an in-memory HTTP recorder.

```bash
./bin/forest api forest.HandleJSON --version checkout
./bin/forest api forest.TenantSession --version checkout
go test -v ./cmd/forest/internal/apiexamples/quotes ./cmd/forest/internal/apiexamples/tenants
```

`TestQuotes` sends three pages to `POST /quotes` and checks for a 24-cent quote and status `201`. A missing key returns `401` before decoding. With a valid key, an empty body, a second JSON value or zero pages returns `400`.

`TestStudioMembership` calls both `/studios/ink/me` and `/studios/ink/profile`. The first route checks the authenticated principal’s metadata. The second passes the complete `Authorization` value to a session lookup and checks the studio from `r.PathValue("studio")`. Both return `401` for unknown credentials and `404` when a member of `ink` requests `paper`. Keep resource queries scoped to the authenticated studio when adding data access.

### Test the MCP example in a fresh package

Start at the root of a trusted application using the published v0.6.0 dependency. The following commands use `jq` to extract the two files into a new subdirectory. Review the source before running it.

```bash
demo=$(mktemp -d ./.forest-example-XXXXXXXX)
forest api mcp.AddTool --json > "$demo/lookup.json"
jq -er '.implementation.files[] | select(.name == "main.go") | .code' "$demo/lookup.json" > "$demo/main.go"
jq -er '.implementation.files[] | select(.name == "main_test.go") | .code' "$demo/lookup.json" > "$demo/main_test.go"
cat "$demo/main.go" "$demo/main_test.go"
```

An HTTP app may need additional dependencies to compile an MCP package. Test against a copy of its module file so that Go can resolve those imports without changing the app's `go.mod` or `go.sum`.

```bash
cp go.mod "$demo/check.mod"
if test -f go.sum; then cp go.sum "$demo/check.sum"; fi
go test -v -mod=mod -modfile="$demo/check.mod" "$demo"
```

Expect `TestDistance` to pass without a network listener or API credentials. Use `go run -modfile="$demo/check.mod" "$demo"` only when you want a client to communicate over stdio.

The optional top-level `implementation` contains `files`, `setup`, `test`, `run` and a `source` directory in the CLI tree. The CLI bundles these reviewed examples and checks their required function and method signatures against the selected catalog. It returns at most one per lookup. If those signatures are missing or different, you still get matching declarations. For example, v0.1.0 has `mcp.AddTool` but lacks the in-memory client, so the MCP implementation is absent. Check for `implementation` before extracting files in automation.

## Compare a release with a checkout

For a reproducible comparison, run these commands from a trusted Forest framework checkout with the v0.5.0 tag available locally.

```bash
make cli
(cd docs && go run ./scripts/catalog.go)
./bin/forest api trajectdb.New --version checkout --json
./bin/forest api trajectdb.New --version v0.5.0 --json
```

The checkout has `trajectdb.New`. The v0.5.0 tag returns `total: 0`. An empty result means the index was available and the query found no match. A missing release index produces an error instead. Verify the spelling and package before deciding to upgrade.

| Provenance | Source |
| --- | --- |
| `source-tree` | Go declarations in the selected framework checkout. |
| `tag-snapshot` | A catalog generated from the exact Git tag under `docs/.cache/forest-api`. |
| `module-cache` | A locally downloaded Forest dependency, available to the CLI. |

The catalog command generates snapshots for supported release tags reachable from the checkout. For application code that uses a local replacement, inspect the actual dependency with `go list -m github.com/nuulabhq/goforest` in a trusted workspace. A replacement or active Go workspace requires an explicit version. The lookup never follows paths from replacement directives.

```bash
forest api ai.GenerateText --api-dir /path/to/goforest --version checkout
forest api ai.GenerateText --api-dir /path/to/goforest --version v0.5.0
```

Use `--api-dir` for the framework root, separate from the app being inspected. This confines the lookup to that tree and its snapshots. The `required_version` field still records the project's declaration. Read `warning` before using a result from a different version.

## Give an agent the same reference

From the framework root, generate the snapshots above, then use the following launch command in a [local MCP client](/docs/cli-deployment/agent-cli).

```bash
./bin/forest mcp serve --root /path/to/apps --read-only \
  --api-dir "$PWD" --docs-dir "$PWD/docs/content"
```

Call `forest_api` with an existing app directory under the workspace. This request returns the same MCP source files and test when the selected version supports them.

```json
{
  "project": "park",
  "query": "mcp.AddTool",
  "example": true,
  "limit": 1
}
```

Use `"example": false` to keep a response short. Omitting the field includes implementations automatically for supported fully qualified symbols. A client can inspect `implementation.files` and adapt the code to the app. The tool itself never writes files or runs the test.

The server indexes the selected framework and its tag snapshots at startup. Restart it after changing sources or regenerating catalogs. It cannot look through the operator's module cache or accept a framework directory from a tool call. If a workspace makes the version ambiguous, add `"version": "checkout"` or an exact release to the request after verifying the source.

Use `forest_docs_search` to learn the pattern, `forest_api` to confirm the call and [`forest_doctor`](/docs/cli-deployment/doctor) to check the wiring. Compile and test the change in the target application.
