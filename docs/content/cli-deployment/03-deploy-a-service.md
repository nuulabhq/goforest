# Build and release a service binary

Package the application you generated, check its embedded dependencies and rehearse startup and shutdown on a separate port.

For an existing Railway, Render or Better Stack Cloud target, see [deploy a release and automate future pushes](/docs/cli-deployment/cloud-deployments).

## Pick the right build target

The Forest repository's root Dockerfile builds `./cmd/forest`. Its entry point runs the framework CLI. A generated project has its own `main.go`. Build that package from its own module root to run your service.

From [the permits application](/docs/cli-deployment/generate-a-feature), run the following checks.

```bash
go list -f '{{.ImportPath}} {{.Name}}' .
go list -m github.com/nuulabhq/goforest
go test -count=1 ./...
go build -trimpath -o ./ranger-api .
go version -m ./ranger-api
```

Expect the first line to read `example.org/ranger-api main`. In the binary metadata, find the application path, the selected Forest dependency and any replacements. Compare these with your intended release before publishing the artifact. A local checkout replacement may have made the build succeed on one workstation while leaving your build container without the same path.

## Use a service-specific container

Choose `--docker` when creating an HTTP application to [generate a Dockerfile and Compose service](/docs/cli-deployment/starter-options#run-the-generated-compose-service). That build handles embedded web bundles and includes a data volume for SQLite.

The default API without frontend dependencies can be built as a static Linux binary with this Dockerfile in its application directory. Keep development environment files, local binaries and VCS metadata out of the build context. Supply runtime configuration through your deployment environment.

```dockerfile
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -o /out/ranger-api .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/ranger-api /ranger-api
ENV PORT=8080
ENTRYPOINT ["/ranger-api"]
```

This assumes all application dependencies support `CGO_ENABLED=0`. If you choose a database driver with native dependencies, test that build against an appropriate runtime image. Check application assets and writable directories explicitly. A local template or SQLite file beside your source tree will be absent from the final stage unless you package or mount it.

### Budget container memory

Give the container a hard limit and leave room for memory outside Go. With the default `net/http` server, pass `GOMEMLIMIT` explicitly. The rehearsal below gives the container 768 MiB and Go a soft target of 600 MiB.

If you enabled [fastengine](/docs/http-controllers/http-engines#manage-garbage-collection), omit `-e GOMEMLIMIT=600MiB` to try automatic detection. When serving starts on Linux, the engine sets Go’s target to 90% of the smallest visible cgroup hard limit, about 691.2 MiB in this example. It preserves an explicit environment setting or a finite limit set by the application. Check the startup log for `memory_limit_bytes` and `cgroup_limit_bytes` when detection takes effect.

Load test with realistic uploads, caches and concurrency. A soft target can be exceeded. Keep the explicit lower target if native libraries or other processes share the budget.

## Rehearse the rollout

Start a container in a test environment and bind a loopback port.

```bash
docker build -t ranger-api:check .
docker run --rm --name ranger-check --memory=768m -e GOMEMLIMIT=600MiB \
  -p 127.0.0.1:8081:8080 ranger-api:check
```

In a second terminal check both readiness and the real feature route.

```bash
curl -i http://localhost:8081/ready
curl -i http://localhost:8081/api/permits
docker stop --time 30 ranger-check
```

Expect the permits response to match the local binary. A healthy process serving the wrong version of the application can pass a generic readiness check. Inspect startup logs for unexpected address bindings or missing providers. Confirm the process exits cleanly on the stop signal before directing traffic to a replacement.

## Keep rollback practical

Store the previous known-good binary or image identifier, its runtime configuration and the schema version it requires. Test both versions against any additive schema change. If the new process fails, pause traffic to that instance and compare its module metadata with the last good build. See [rolling back a release](/docs/upgrading/rehearsal) and [graceful shutdown](/docs/reliability-standalone/graceful-shutdown) for failure scenarios.
