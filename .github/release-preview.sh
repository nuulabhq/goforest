#!/usr/bin/env bash
# Build and smoke-test the CLI and its library together without publishing.
set -euo pipefail
root=$(pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export GOWORK=off
tag=${CANDIDATE:-v0.6.0}
[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || exit 2
module=github.com/nuulabhq/goforest
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X $module/version.Version=$tag" -o "$tmp/forest" ./cmd/forest
cd "$tmp"
for kind in minimal api mcp; do
  ./forest new "sample-$kind" --starter "$kind" --module "example.org/sample-$kind"
  grep -Fx "require $module $tag" "sample-$kind/go.mod"
  (
    cd "sample-$kind"
    go mod edit -replace="$module=$root"
    if [ "$kind" = api ]; then
      ../forest generate resource Order --tenant --pagination --validation --tests
    fi
    go mod tidy
    ../forest test --agent
  )
done
echo "Verified $tag HTTP, minimal and MCP starters against this checkout."
