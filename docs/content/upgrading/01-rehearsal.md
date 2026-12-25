# Rehearse an upgrade and rollback

Compare two builds of the same application with identical requests, verify which dependency each uses and decide when a rollback is safe.

## Establish a known-good build

Start in a clean copy of the application. Record the commit, configuration, toolchain and selected modules. Use a disposable database seeded with representative data. A production database cannot safely act as a migration rehearsal.

```bash
go version
go env GOMOD GOWORK
go list -m -json github.com/nuulabhq/goforest
go test -count=1 ./...
go build -trimpath -o ./baseline .
go version -m ./baseline
```

If the output names a replacement directory, record the revision of that directory too. A local `go.work` or `replace` directive can continue selecting the old source after `go get` changes the required version. An installed CLI version describes yet another binary.

Choose a few requests that reveal behavior a compile check can miss. For [the trail log](/docs/learn), create a trail, submit an invalid edit and read it back. Keep the HTTP status, validation fields, final stored value and relevant OpenAPI paths. Exclude per-request IDs and timestamps from comparisons.

## Build the candidate separately

For an application moving to v0.5.0, read the [release-specific notes](/docs/upgrading) between the baseline and target. In the disposable copy run the following commands and review the complete dependency diff.

```bash
go get github.com/nuulabhq/goforest@v0.5.0
go mod tidy
git diff -- go.mod go.sum
go list -m -json github.com/nuulabhq/goforest
go test -count=1 ./...
go build -trimpath -o ./candidate .
go version -m ./candidate
```

Compare the selected version in the resulting binary with the target. If the application uses a separate command package such as `./cmd/server`, use that package as the build target for both binaries. Run the same request sequence against fresh copies of the fixture. A reused database could turn the second create request into an update and invalidate the comparison.

## Rehearse overlapping versions

For a rolling deployment the periods with two versions running are often the most revealing. Try the following combinations against a shared disposable store.

| Producer | Consumer | What to check |
| --- | --- | --- |
| Old API | New worker | A job queued before deployment still decodes and finishes. |
| New API | Old worker | A new optional field does not cause an old worker to discard the job. |
| New writer | Old reader | A row created during rollout remains readable after rollback. |
| Old workflow | New engine | The saved run's step order, identifiers and decisions retain their meaning. |

If the new version requires a mandatory field, introduce the compatible reader before switching producers. For long-running work see [workflow recovery](/docs/ai-workflows-mcp/durable-workflows). Use [migration checks](/docs/orm-data/migrations) before changing persisted data.

## Decide whether to continue

Stop the rollout on unexpected response changes, broken pending work or a failed readiness transition. Keep the failing case and the exact two binary versions. If the old application reads the new state correctly, restore the previous artifact and configuration, then replay the same requests. If it cannot read the new state, pause writes and use the rehearsed data recovery plan. Restoring source files alone cannot undo an external action or recreate a dropped column.
