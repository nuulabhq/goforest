package deploy

import (
	"fmt"
	"regexp"
	"strings"
	"text/template"
)

// Branch filters in Actions are glob patterns. Accept a literal branch only.
var branchComponent = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)

// Workflow renders a GitHub Actions workflow without writing files, reading
// credentials or contacting a provider. image is an untagged GHCR repository.
func Workflow(t Target, branch, image string) (string, error) {
	if err := t.Validate(); err != nil {
		return "", err
	}
	for _, part := range strings.Split(branch, "/") {
		if branch == "HEAD" || !branchComponent.MatchString(part) || strings.Contains(part, "..") ||
			strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") {
			return "", fmt.Errorf("use a literal branch such as main or release/v1")
		}
	}
	if image != "" {
		if t.Provider != "betterstack" {
			return "", fmt.Errorf("--image only applies to Better Stack workflows")
		}
		if !strings.HasPrefix(image, "ghcr.io/") || strings.Count(image, "/") < 2 {
			return "", fmt.Errorf("--image must be a GHCR repository such as ghcr.io/team/app")
		}
		if err := ValidateImageRepository(image); err != nil {
			return "", err
		}
	}
	var out strings.Builder
	err := workflowTemplate.Execute(&out, struct {
		Target
		Branch, Image string
	}{t, branch, image})
	return out.String(), err
}

// Keep deploy on a fresh runner without a checkout. Tests and Docker builds
// execute project code and must never get access to provider credentials.
var workflowTemplate = template.Must(template.New("deploy").Delims("<%", "%>").Parse(`name: 'Forest deploy <% .Provider %> <% .Service %>'
on:
  push:
    branches: ['<% .Branch %>']

permissions: {}
concurrency:
  group: ${{ github.workflow }}
  cancel-in-progress: false
defaults:
  run:
    shell: bash
env:
  FOREST_CLI_VERSION: ${{ vars.FOREST_CLI_VERSION }}

jobs:
  test:
    if: ${{ !github.event.deleted }}
    runs-on: ubuntu-24.04
    permissions:
      contents: read
    steps:
      - name: Check the Forest CLI version pin
        run: |
          if [[ ! "$FOREST_CLI_VERSION" =~ ^(v[0-9]+\.[0-9]+\.[0-9]+|[0-9a-f]{40})$ ]]; then
            echo "Set the FOREST_CLI_VERSION variable to a release or full commit SHA with forest deploy."
            exit 1
          fi
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - uses: actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0
        with:
          go-version-file: go.mod
      - uses: actions/setup-node@8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce # v7.2.0
        if: hashFiles('web/package.json') != ''
        with:
          node-version: '24'
          package-manager-cache: false
      - name: Build embedded web assets
        if: hashFiles('web/package.json') != ''
        working-directory: web
        run: |
          npm install --global pnpm@12.29.0
          pnpm install --frozen-lockfile
          pnpm build
      - run: go test -race ./...
<% if eq .Provider "betterstack" %>
  publish:
    needs: test
    runs-on: ubuntu-24.04
    permissions:
      contents: read
      packages: write
    outputs:
      revision: ${{ steps.image.outputs.revision }}
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
        with:
          persist-credentials: false
      - name: Publish the image and capture its immutable digest
        id: image
        env:
          GHCR_TOKEN: ${{ secrets.GITHUB_TOKEN }}
          IMAGE: '<% if .Image %><% .Image %><% else %>ghcr.io/${{ github.repository }}<% end %>'
        run: |
          image="${IMAGE,,}"
          printf '%s' "$GHCR_TOKEN" | docker login ghcr.io -u "$GITHUB_ACTOR" --password-stdin
          unset GHCR_TOKEN
          trap 'docker logout ghcr.io' EXIT
          docker buildx build --push --tag "$image:$GITHUB_SHA" --metadata-file "$RUNNER_TEMP/image.json" .
          digest="$(jq -er '."containerimage.digest"' "$RUNNER_TEMP/image.json")"
          [[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]
          echo "revision=$image@$digest" >> "$GITHUB_OUTPUT"
<% end %>
  deploy:
    needs: <% if eq .Provider "betterstack" %>publish<% else %>test<% end %>
    runs-on: ubuntu-24.04
    timeout-minutes: 30
    steps:
      - uses: actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0
        with:
          go-version: '1.26.x'
          cache: false
      - name: Install Forest CLI
        run: |
          go install "github.com/nuulabhq/goforest/cmd/forest@$FOREST_CLI_VERSION"
          echo "$(go env GOPATH)/bin" >> "$GITHUB_PATH"
      - name: Deploy and wait for rollout
        env:
          SERVICE: '<% .Service %>'<% if eq .Provider "betterstack" %>
          NAMESPACE: '<% .Namespace %>'
          CONTAINER: '<% .Container %>'
          REVISION: ${{ needs.publish.outputs.revision }}
          KUBECONFIG_YAML: ${{ secrets.BETTERSTACK_KUBECONFIG }}
        run: |
          : "${KUBECONFIG_YAML:?Set BETTERSTACK_KUBECONFIG to the cluster kubeconfig}"
          BETTERSTACK_KUBECONFIG="$(mktemp "$RUNNER_TEMP/forest-kube.XXXXXXXX")"
          export BETTERSTACK_KUBECONFIG
          trap 'rm -f "$BETTERSTACK_KUBECONFIG"' EXIT
          printf '%s\n' "$KUBECONFIG_YAML" > "$BETTERSTACK_KUBECONFIG"
          unset KUBECONFIG_YAML
          forest deploy betterstack --service "$SERVICE" --namespace "$NAMESPACE" --container "$CONTAINER" --revision "$REVISION" --apply --wait
<% else if eq .Provider "railway" %>
          ENVIRONMENT: '<% .Environment %>'
          RAILWAY_TOKEN: ${{ secrets.RAILWAY_TOKEN }}
        run: forest deploy railway --service "$SERVICE" --environment "$ENVIRONMENT" --revision "$GITHUB_SHA" --apply --wait
<% else %>
          RENDER_API_KEY: ${{ secrets.RENDER_API_KEY }}
        run: forest deploy render --service "$SERVICE" --revision "$GITHUB_SHA" --apply --wait
<% end %>`))
