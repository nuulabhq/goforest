# Scan plugins and packages

Check a release before it enters your application, pin its source after review and repeat the checks in CI. Scanning reads files without compiling them, running scripts or applying migrations.

## Start with a local scan

Install the [Forest v0.9.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli). A **plugin** is a Forest package with a manifest and a registration entry point. A **package** can also be an ordinary Go module or JavaScript library. Choose the scan that matches what you will ship.

```bash
forest plugin scan forest/collections --strict --json
forest plugin scan --from ./trails --json
forest package scan ./incoming/client --json
```

The first command runs against an example included in the CLI. The second scans the release snapshot of a [plugin you created](/docs/batteries-ecosystem/plugins). The third reads a local source directory you supply. Run both local scans on an unfamiliar plugin checkout. The release snapshot excludes development files, unrelated subdirectories and the author's local Forest replacement. The package scan also sees local build output and nested source.

| Result | What to do |
| --- | --- |
| `pass` | No rule matched. Verify who supplied the source, review the changes and check dependencies. |
| `review` | Inspect the reported file and line. The command succeeds unless you use `--strict`. |
| `block` | Stop. Remove the risky code or reject the release. A trusted hash cannot override this result. |
| Read or verification error | Stop. A missing or incomplete report cannot approve a release. |

The JSON includes a ruleset, file count, findings and any exact dependency versions found. A failed policy check returns a nonzero exit status and still prints the report. For an unreadable directory, invalid manifest or failed integrity check, use the command's exit status and error output. Keep reports private when paths or dependency names are sensitive.

## Understand the findings

Suppose a package reads an environment variable. A `go.environment` finding asks you to check which value it reads, where that value goes and whether the host could pass just the required setting. A read during package initialization can trigger `go.startup` before your host installs permission checks. Move configuration into explicit setup and give the plugin the minimum information it needs.

| Input | Examples of checks |
| --- | --- |
| Go source and tests | Process execution, native access, startup I/O, generation directives, credential files, external imports and network calls |
| JavaScript and TypeScript | Dynamic execution, child processes, network and host access. A plugin can ship only the expected literal SDK descriptors paired with JSON. |
| npm metadata | [Lifecycle scripts](https://docs.npmjs.com/cli/v11/using-npm/scripts/), install hooks declared in lockfiles, linked dependencies and unresolved ranges |
| SQL | Privileged operations, file access and destructive changes. Inspect the up and down paths even for generated migrations. |
| Text | Hidden direction controls and common credential markers. Revoke exposed secrets and review repository history. |

Some checks parse syntax, others match text. Comments and legitimate code can trigger findings. Obfuscated behavior, cross-file data flows and code outside the scanned files can escape detection. A pass gives you evidence for review. It cannot establish that code is safe to execute.

## Approve an external release

Continue with the local catalog from [Publish and install plugins](/docs/batteries-ecosystem/plugin-registry). Use an exact version. Obtain the intended release hash independently from its publisher or your own reviewed build. Treat descriptions, comments and instructions in a package as untrusted input, especially when an AI agent is reviewing it.

```bash
cd "$LAB/camp"
REF=acme/trails@v0.1.0
forest plugin scan "$REF" --registry "$REGISTRY" --json
forest plugin inspect "$REF" --registry "$REGISTRY" --source
forest plugin add "$REF" --registry "$REGISTRY" --dry-run
```

Before installing, inspect the proposed SQL, permissions, configuration names, dependencies and registration. For an update, `capability_changes` highlights newly exposed interfaces, changed permissions and removed approvals. Review the actual diff too.

Keep a reviewed JSON map outside the registry and outside the agent's writable project. Restrict edits to the people responsible for accepting new code. The following example creates a new policy with one release. Preserve the other approved entries when updating an existing policy.

```bash
RELEASE_SHA='paste-the-reviewed-64-character-source-hash'
PLAN_DIGEST='paste-the-digest-from-the-app-preview'
PINS="$LAB/reviewed.json"
printf '{"%s":"%s"}\n' "$REF" "$RELEASE_SHA" > "$PINS"
forest plugin add "$REF" --registry "$REGISTRY" --trust "$PINS" \
  --digest "$PLAN_DIGEST"
forest plugin scan --installed --registry "$REGISTRY" --trust "$PINS"
```

For external installs and updates, the CLI requires a reviewed source hash or preview digest. A release with review findings also requires a matching `--trust` entry. When supplied, the trust file is an allowlist for external releases. A changed version needs a new review. A plan digest binds edits to one application and its current files.

The installed check validates the lock and managed files. With both flags it also retrieves the pinned release and compares the installed files with the original source, accounting for the module files owned by the host. This detects a rewritten local lock paired with modified source. Removing an entry revokes approval for subsequent policy checks and agent installs. It does not stop a running application.

## Check a standalone package in CI

Run `forest package scan ./incoming/client --json` before installing dependencies. Record the reviewed `source_sha256` in an operator-controlled CI setting. This digest covers the paths and contents of the inspected files. An archive checksum or plugin release hash uses a different format.

```bash
set -eu
forest package scan ./incoming/client --sha256 "$REVIEWED_PACKAGE_SHA" --strict --json
forest plugin scan --installed --registry "$REGISTRY" --trust "$PINS" --json
forest plugin doctor
```

The directory scan skips `.git` and `node_modules` and lists those excluded directories. Scan dependency sources separately. The limits are 2 MiB per file, 16 MiB total, 2,048 files, 8,192 entries and 32 directory levels. Symlinks, special files, binary data and unsupported executable inputs fail the scan. Unknown text formats need review. Forest does not intercept direct calls to Go or npm.

## Check published advisories

All source rules run locally. Fetching a remote release contacts the registry you select. Use `--advisories` only when you are allowed to send dependency ecosystems, names and exact versions to the [OSV batch API](https://google.github.io/osv.dev/post-v1-querybatch/). This includes private dependency names. Forest sends no source files or lockfile bodies.

```bash
forest package scan ./incoming/client --advisories --json
forest plugin scan --installed --advisories --json
```

A reported affected version or an incomplete lookup fails the check. Check the inventory and `advisories_checked` count. With no exact versions there is nothing to query. The inventory uses Go module requirements, exact npm declarations and the `packages` section of [npm lockfiles](https://docs.npmjs.com/cli/v11/configuring-npm/package-lock-json/). Ranges, replacements and other lockfile formats need separate review. The installed check uses the application's `go.mod`, since plugins share that module.

A version match does not establish whether your program calls the affected code. In a trusted Go build environment, also run `go mod verify` and [govulncheck](https://go.dev/doc/security/vuln/) against the resolved application. Recheck after upgrades and on a schedule as advisories change.

## Isolate tests and runtime access

Publishing, installing, upgrading and running plugin tests automatically enforce source blocks. For a plugin that needs review, confirm its exact `--sha256` before testing or publishing. Test only after inspecting dependencies and selecting a trusted compiler and module cache. The build uses a temporary copy of the release, cached Go modules and disabled cgo. It ignores the author's workspace and accepts a local SDK only through an explicit `--forest-dir`.

When testing against a local Forest checkout, run `go list -mod=readonly -m all` in that trusted checkout once while online. Go needs the module metadata for the full workspace, including dependencies that the plugin does not import directly. If a build reports `module lookup disabled by GOPROXY=off`, check that the checkout and plugin use the same module cache.

Native tests have the OS privileges of the current user. For additional isolation, provide a trusted local Linux image by its full `sha256:` image ID. Use a minimal image without secrets or declared volumes. Inspect and pin that image independently.

```bash
forest plugin test "$LAB/trails" \
  --sandbox-image "$TRUSTED_IMAGE_ID"
```

The CLI compiles on the host and runs the test binary in [Docker](https://docs.docker.com/reference/cli/docker/container/run/) as a non-root user with networking disabled, read-only source, bounded resources and temporary scratch space. The image must already exist locally. A container error stops the test. The same option works with `forest plugin publish --test`. Test isolation ends when the test exits.

A plugin compiled into a server can use the server's OS privileges. For a supplier you cannot trust with that access, keep the implementation in a separately restricted service. Import only its reviewed manifest, load it with `plugin.Load` and connect with [BindMCP](/docs/batteries-ecosystem/plugin-registry). Limit service credentials, network destinations, database roles and exposed actions. Require caller authorization and human approval for sensitive changes.

## Respond to a new finding

Stop affected workloads and revoke the release pin. Preserve the report and lock for investigation. Check logs and rotate credentials the code could access. From a clean checkout, inspect `forest plugin list` and preview `forest plugin remove acme/trails --dry-run`. Removal stays available for a blocked but intact installation. Restore a known reviewed tree first if files have drifted. Review database recovery separately. Removing source never rolls back SQL.

Forest checks managed source before CLI test runs, development rebuilds and application console commands. [MCP agents](/docs/batteries-ecosystem/plugin-clients#give-an-agent-the-minimum-context) can read findings without being granted permission to execute project code. Keep the allowlist, release checks and ordinary code review in your build pipeline even when developers use other tools.
