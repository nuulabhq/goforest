# Deploy to Railway, Render or Better Stack Cloud

Preview an exact release, send it to an existing service and follow the rollout. Once staging works, generate a GitHub Actions workflow that runs tests before each deployment.

## Preview a release offline

Use the [v0.8.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli). The v0.5.0 CLI predates these commands. Try a plan with a sample service ID and commit. This works without a project, credentials or a network connection.

```bash
forest deploy render --service srv-trails \
  --revision 0123456789abcdef0123456789abcdef01234567 --json
```

```json
{
  "target": { "provider": "render", "service": "srv-trails" },
  "revision": "0123456789abcdef0123456789abcdef01234567",
  "action": "Deploy this commit from the service's connected repository",
  "requires": "RENDER_API_KEY"
}
```

The plan checks the input format. Only `--apply` sends a deployment request. Forest leaves service creation, domains, application secrets and [database migrations](/docs/cli-deployment/database-commands) to your deployment environment.

| Provider | Existing target | What Forest ships |
| --- | --- | --- |
| Railway | A GitHub-connected service in a specific environment | A pushed 40-character commit SHA |
| Render | A Git-backed service | A pushed 40-character commit SHA |
| Better Stack Cloud | A container in a Kubernetes Deployment | A published image pinned by its SHA-256 digest |

## Prepare the application

For a new API, use the [generated Dockerfile](/docs/cli-deployment/starter-options#run-the-generated-compose-service) to keep the build consistent across providers.

```bash
forest new trails --docker
cd trails
go mod tidy
go test -race ./...
```

Commit the application including `go.mod`, `go.sum`, `Dockerfile` and `.dockerignore`. For Vue, React or Noxid, run `(cd web && pnpm install && pnpm build)` and commit `web/pnpm-lock.yaml` too. Keep `.env` local. Set runtime variables such as `DATABASE_URL` on your service.

For [Noxid](/docs/cli-deployment/starter-options#edit-and-deploy), the generated Dockerfile expects `web/assets/dist/` in its build context. A Git deployment starts with a fresh checkout and this directory is ignored. Build the bundle on the remote builder before Docker runs, or build and ship the image from CI. A successful build on your laptop alone leaves the assets out of a Git deployment.

Push the commit to the connected repository. Forest sends the revision to Railway or Render, so changes that exist only on your machine stay local. Configure the service to build the application Dockerfile. The HTTP starter listens on `PORT` and defaults to 8080. Set its health check path to `/ready`.

## Deploy a Railway service

Copy the service and environment IDs from Railway into `SERVICE_ID` and `ENVIRONMENT_ID`. Set `RAILWAY_TOKEN` in your shell through a secret manager using a [project token for that environment](https://docs.railway.com/integrations/api). The CLI also accepts `RAILWAY_API_TOKEN` for an account or workspace token. The project token takes precedence.

```bash
revision="$(git rev-parse HEAD)"
forest deploy railway --service "$SERVICE_ID" --environment "$ENVIRONMENT_ID" \
  --revision "$revision"
```

Check the environment and commit in the plan. [Railway checks the commit against the connected repository](https://docs.railway.com/integrations/api/manage-services). To submit it and follow the rollout, run the same command with `--apply --wait`.

```bash
forest deploy railway --service "$SERVICE_ID" --environment "$ENVIRONMENT_ID" \
  --revision "$revision" --apply --wait
```

## Deploy a Render service

Set `SERVICE_ID` to the Render service ID, such as `srv-trails`. Supply `RENDER_API_KEY` in the environment with permission to [trigger a deploy](https://api-docs.render.com/reference/create-deploy) and read its status.

```bash
revision="$(git rev-parse HEAD)"
forest deploy render --service "$SERVICE_ID" --revision "$revision"
```

Review the service ID and SHA. To start the build and return immediately, add `--apply` and request a JSON response.

```bash
forest deploy render --service "$SERVICE_ID" --revision "$revision" --apply --json
```

Without `--wait`, the command can return `pending`. Save its `id` and use it as `DEPLOYMENT_ID` below. If Render accepts a queued release without returning an ID, check the deployment history in the dashboard before retrying. Forest cannot identify that rollout automatically.

## Roll out a Better Stack Cloud image

Use a [managed Kubernetes cluster](https://betterstack.com/docs/cloud/kubernetes/kubectl/) with a running Deployment and at least one replica. This example updates the `web` container of `trails` in the `staging` namespace. The cluster must be able to pull the image, including credentials for a private registry.

Install `kubectl` and set `BETTERSTACK_KUBECONFIG` to the absolute path of a [trusted kubeconfig](https://kubernetes.io/docs/concepts/configuration/organize-cluster-access-kubeconfig/). Verify its current context and the target before applying a change. The deploying identity needs `get` and `patch` on that Deployment.

```bash
export BETTERSTACK_KUBECONFIG="$HOME/.kube/trails-staging.yaml"
kubectl --kubeconfig "$BETTERSTACK_KUBECONFIG" config current-context
kubectl --kubeconfig "$BETTERSTACK_KUBECONFIG" -n staging get deployment trails
```

For a manual release, set `IMAGE` to a repository such as `ghcr.io/your-team/trails`. Sign in to the registry and run this from a clean application checkout. Docker builds and pushes the current directory. Capture the [image digest from Buildx](https://docs.docker.com/reference/cli/docker/buildx/build/) with `jq` so a later change to a tag cannot change which image you deploy.

```bash
metadata="$(mktemp)"
docker buildx build --platform linux/amd64 --push \
  --tag "$IMAGE:$(git rev-parse HEAD)" --metadata-file "$metadata" .
digest="$(jq -er '."containerimage.digest"' "$metadata")"
rm -f "$metadata"
revision="$IMAGE@$digest"
forest deploy betterstack --service trails --namespace staging --container web \
  --revision "$revision"
```

Choose a platform that matches your worker nodes. After verifying the plan, apply it.

```bash
forest deploy betterstack --service trails --namespace staging --container web \
  --revision "$revision" --apply --wait
```

Forest patches only the named container's image. If it already uses that digest, Forest checks the existing rollout. The result becomes `live` when the Deployment has observed the change and all desired replicas are updated, ready and available.

## Follow a deployment without resubmitting

Run the command for your provider. Railway and Render use their returned deployment ID. Better Stack uses the full image reference as its ID.

```bash
forest deploy status railway --service "$SERVICE_ID" --environment "$ENVIRONMENT_ID" \
  --id "$DEPLOYMENT_ID" --wait
forest deploy status render --service "$SERVICE_ID" --id "$DEPLOYMENT_ID" --wait
forest deploy status betterstack --service trails --namespace staging --container web \
  --id "$revision" --wait
```

Omit `--wait` for one status check. Add `--json` for scripts. A failed rollout returns a nonzero exit code. The default deadline is 15 minutes. Use `--timeout 25m` for a slower build. Stopping the wait leaves the remote deployment running.

After `live`, check your service URL and a real endpoint. For the starter, set `BASE_URL` to the public origin without a trailing slash.

```bash
curl -fsS "$BASE_URL/ready"
curl -fsS "$BASE_URL/api/greetings/Timber"
```

If the new release fails, inspect the provider logs. Check [schema compatibility](/docs/upgrading/rehearsal) before deploying a previous known-good commit or image.

## Deploy automatically on push

Run `forest deploy init` in the application's repository root. Add `--print` to inspect the workflow without writing it. Pick one provider and remove `--print` to create `.github/workflows/forest-<provider>.yml`. Forest refuses to replace an existing workflow.

```bash
forest deploy init railway --service "$SERVICE_ID" --environment "$ENVIRONMENT_ID" \
  --branch main --print
forest deploy init render --service "$SERVICE_ID" --branch main --print
forest deploy init betterstack --service trails --namespace staging --container web \
  --branch main --image ghcr.io/your-team/trails --print
```

1. Choose a literal branch such as `main` or `release/v1`. Disable any provider-side deployment trigger for that branch so pushes go through one release process. [Render's API leaves automatic deployments enabled](https://api-docs.render.com/reference/create-deploy) if you previously enabled them.
2. Under **Settings → Secrets and variables → Actions**, set the repository **variable** `FOREST_CLI_VERSION` to a published `vX.Y.Z` tag or a full 40-character lowercase commit SHA of `github.com/nuulabhq/goforest` containing `forest deploy`. A local checkout alone cannot supply the CLI to GitHub's runner. Wait for a reachable revision before enabling the workflow.
3. Add the [Actions secret](https://docs.github.com/en/actions/how-tos/write-workflows/choose-what-workflows-do/use-secrets) for your target from the table below. Review the generated YAML, protect the deployment branch and commit the file. Pushing that commit to the selected branch can trigger the first release.

| Workflow | Repository secret | Required value |
| --- | --- | --- |
| Railway | `RAILWAY_TOKEN` | Project token for the target environment |
| Render | `RENDER_API_KEY` | API key for the target service |
| Better Stack | `BETTERSTACK_KUBECONFIG` | The trusted, self-contained kubeconfig YAML. The runner writes it to a temporary file and removes it on exit. |

Each workflow builds any bundled frontend and runs `go test -race ./...`. For Noxid, install a [trusted compiler](/docs/cli-deployment/starter-options#choose-a-compiler) on the build runner before the frontend step. A separate runner installs the pinned Forest CLI and calls `forest deploy` with `--apply --wait`. Only the deployment step receives the provider secret.

For Better Stack, an intermediate job [publishes to GitHub Container Registry](https://docs.github.com/en/actions/tutorials/publish-packages/publish-docker-images) with `GITHUB_TOKEN` and passes the digest to the deployment job. The default image is `ghcr.io/<owner>/<repository>` in lowercase. Use `--image` for a different GHCR repository without a tag. Verify that the workflow has package write access and that the deployment runner can reach the Kubernetes API.

To let an AI client plan or submit releases through the same CLI, see [Build apps with an MCP agent](/docs/cli-deployment/agent-cli).
