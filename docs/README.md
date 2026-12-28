# Working on the Forest documentation

Install Go 1.26 or later, Node 24 and the pnpm version in [package.json](package.json). From this directory, run the following commands.

```sh
pnpm install --frozen-lockfile
pnpm dev
```

Open the [site](http://127.0.0.1:4500/), [documentation](http://127.0.0.1:4500/docs) or [3D map](http://127.0.0.1:4500/?map=3d#park-explorer) on the same machine. The dev server binds to IPv4 loopback and reports an error if port 4500 is busy. Use `127.0.0.1` if your client resolves `localhost` only to IPv6. A Forest application’s own `/docs` endpoint serves its OpenAPI explorer on the application's port.

## Content and reference

The [framework comparison](framework-docs-review.md) explains the teaching sequence and records the latest coverage audit. The [Laravel for Go feature inventory](laravel-go-feature-audit.md) compares all 63 topics with the implementation and includes a repeatable PostgreSQL check.

- Keep the overview files in [content](content/). Register each new overview in `GUIDE_CATALOG` and add its API and example links to `related` in [the renderer](server/utils/docs.ts). Keep existing URL slugs and section anchors stable. Add a legacy anchor when renaming a linked heading.
- Give each overview a directory named after its URL slug. For example, [the MCP server chapter](content/ai-workflows-mcp/40-mcp-server.md) appears at `/docs/ai-workflows-mcp/mcp-server`. Two-digit prefixes order the chapters and stay out of the URL. The catalog discovers chapter files automatically. AI topic groups use number ranges defined by `chapterGroup`. Add links near the relevant sections of the overview too.
- Begin each chapter with an H1 and a short, single-paragraph introduction separated by blank lines. The introduction appears in the directory and illustrated header. Use H2 and H3 headings for the sticky outline. Include a concrete task, the expected outcome, a failure readers can recognize, and a next step.
- Start a feature chapter with the code a developer would put in a service. Show how to invoke it and what to expect before the regression test. A chapter about a CLI can demonstrate the workflow entirely at the terminal. Use `node scripts/audit-content.mjs` to find chapters that still open with a test.
- Give every standalone Go package and every complete test its own fenced `go` block, including imports. The [chapter runner](tests/chapters.mjs) compiles the packages and runs the tests in isolated directories. Fragments that depend on a preceding edit omit the package declaration. Use `node tests/chapters.mjs --release` to repeat the checks against the published module in a temporary project. Add working server examples to [the HTTP checks](tests/guides.mjs) for actual requests.
- Run `node tests/chapters.mjs` to check the working tree. Set `FOREST_TEST_POSTGRES_URL` and `FOREST_TEST_DSN` to a **disposable** PostgreSQL database to include the optional queue and pool integration checks. The queue test creates schema objects and writes records.
- For an example using an API newer than the current tag, start its Go block with `// Requires Forest after v0.9.0.` using the exact tag. The normal suite still compiles it. The release check reports it separately until the version changes.
- The [catalog generator](scripts/catalog.go) reads the current Go declarations, Go doc comments, test call sites and example applications when Nuxt starts or builds. Edit the original Go files and restart Nuxt to regenerate the reference. Keep the application inventory in [the examples guide](content/14-examples.md) in sync with `../examples`. Per-package notes live in [usage.ts](shared/usage.ts).
- The unprefixed guides and reference describe **Next** (`version=checkout`). Use a full clone with release tags for stable and archived pages. The generator reads each tag at its commit SHA for both the site and the CLI snapshots in `.cache/forest-api`. When a local file differs from the commit, the site identifies the checkout by its input fingerprint and shows the local filename instead of a GitHub link.
- Playground changes that affect generated SQL or scaffold contents need fresh fixtures. Run `node --experimental-strip-types tests/playgrounds.mjs --write` and review the resulting diff under [app/lib/playgrounds](app/lib/playgrounds/). Normal tests compare those files without rewriting them.
- To test Noxid, use a [compiler](content/cli-deployment/06-starter-options.md#choose-a-compiler) that supports `FOREST` resources and install the two Playwright browsers. Run `node --experimental-strip-types tests/playgrounds.mjs --noxid` from `docs/`. This builds a temporary starter and checks the native resource, its cache and the embedded UI against the running Go API.

The editor setup checks in `pnpm test:examples` compare all three documented client configurations and run the read-only stdio calls with the checkout CLI against a generated app. They use the tag snapshots created by Nuxt during setup. They do not install editors or change client settings.

To exercise [the shop tutorial](content/learn/03-shop.md), run `pnpm --dir ../sdks install --frozen-lockfile`, `pnpm --dir ../sdks build` and `node tests/shop.mjs`. The SDK CI job runs this test. It builds the checkout CLI, installs a local SDK archive in a temporary app, checks the TypeScript examples, serves two tenants against SQLite and previews deployment without contacting a host.

Run `node tests/router-migration.mjs` to pass the same requests through Chi, Gin, Echo and Fiber using the registration lines from the [migration guide](content/getting-started/04-router-migration.md). The script uses one temporary Go module per router. Add `--release` to exercise the published Forest dependency.

## Focused reads for agents

For a first request, use `/api/quickstart`. The homepage advertises it in a JSON link and `/llms.txt` includes a versioned link. The response separates the selected docs `version` from the installable `release`. Next and the current stable release include two starter recipes and list the CLI and MCP entry points under `discovery`. Older tags return their own install command and focused API links. Preview and generation are separate steps so the reader can inspect proposed writes.

The homepage and this endpoint use [the same commands](shared/quickstart.ts). The playground tests run both against the published CLI in temporary directories, verify the module version, then start the generated programs on temporary ports and request their routes. The first run needs the published Go modules. For offline checks with a populated Go module cache, use `GOPROXY="file://$(go env GOMODCACHE)/cache/download" node --experimental-strip-types tests/playgrounds.mjs`.

List snapshots at `/api/versions`. Use the release in your application's `go.mod` or select `checkout` for Next. The same `version` parameter works on `/llms.txt`, `/llms-full.txt` and the following requests.

```text
/api/search?version=v0.5.0&q=forest.New&compact=1&limit=3
/api/reference/forest?version=v0.5.0&symbol=New
/api/docs/getting-started?version=checkout&section=guide-start&limit=1200
```

Search returns up to 12 hits. For a guide hit use its URL fragment as the section ID. Use `guide-start` for the introduction. Symbol and section reads return plain text inside JSON, defaulting to 2,400 Unicode code points with an 8,000 maximum. Continue with `offset=<next_offset>` until `next_offset` is null. Send the returned `revision` with subsequent requests to detect a changed snapshot via HTTP 409. Unknown releases, sections and symbols return 404.

## Verification

Run the build and checks from this directory.

```sh
pnpm typecheck
pnpm test:examples
pnpm exec playwright install chromium webkit
pnpm build
pnpm preview
```

In a second terminal, run `pnpm test:site` from this directory. Set `DOCS_URL` to the origin if preview uses another port. The site checks exercise guide links, release archives, search results, examples, responsive tables, navigation and the WebGL map. Run `go test -race ./...` from the repository root and from `../examples` for the two Go modules.

The production server runs with `node .output/server/index.mjs`. Deploy the full `.output` directory. Search, archived routes and query-specific playground and example pages use the Nitro server. The build embeds the manual, guides and example sources, so the runtime host needs neither Git nor Go.
