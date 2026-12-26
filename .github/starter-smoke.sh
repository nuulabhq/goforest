#!/usr/bin/env bash
set -euo pipefail
root=$(pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export GOWORK=off GOBIN="$tmp/bin"
export PATH="$GOBIN:$PATH"
go install ./cmd/forest
cd "$tmp"
forest new ranger --module example.com/ranger --database sqlite --verify
cd ranger
forest doctor --json
forest routes --json
forest context --agents
forest g module permits --dry-run
forest g module permits
forest context --agents
go test -race ./...
go run . migrate dry-run
go run . migrate up
go run . seed
go run . queue work --once
python3 - "$root" <<'PY'
import json, subprocess, sys
from pathlib import Path
root = Path(sys.argv[1])
with subprocess.Popen(["forest", "mcp", "serve", "--root", ".", "--api-dir", str(root),
                       "--docs-dir", str(root / "docs/content")],
                      stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True) as p:
    def call(number, name, params):
        message = dict(jsonrpc="2.0", method=name, params=params)
        if number:
            message["id"] = number
        p.stdin.write(json.dumps(message)+"\n")
        p.stdin.flush()
        if number:
            for line in p.stdout:
                response = json.loads(line)
                if response.get("id") == number:
                    return response["result"]
            raise RuntimeError("server stopped")
    call(1, "initialize", dict(protocolVersion="2025-06-18", capabilities={}, clientInfo=dict(name="smoke", version="1")))
    call(0, "notifications/initialized", {})
    tools = call(2, "tools/list", {})["tools"]
    assert all(tool["annotations"]["readOnlyHint"] for tool in tools)
    assert {"forest_context", "forest_api", "forest_docs_read"} <= {t["name"] for t in tools}
    assert call(3,"tools/call",dict(name="forest_context", arguments={}))["structuredContent"]["module"] == "example.com/ranger"
    assert "forest://discover" in {r["uri"] for r in call(4,"resources/list",{})["resources"]}
    guide = json.loads(call(5,"resources/read",{"uri":"forest://discover"})["contents"][0]["text"])
    assert guide["kind"] == "forest" and guide["preview"].endswith("--dry-run")
PY
cd "$tmp"
mkdir existing
cd existing
go mod init example.com/existing
version=$(sed -n 's/^const Release = "\([^"]*\)"/v\1/p' "$root/version/version.go")
go get "github.com/nuulabhq/goforest@$version"
printf 'package existing\nimport "github.com/nuulabhq/goforest"\nvar _ = forest.New\n' > app.go
go test ./...
cd "$tmp"
forest new tools --starter mcp --module example.com/tools --verify
forest new tiny --starter minimal --module example.com/tiny --verify
(
  cd tiny
  forest discover --resource Order --json | python3 -c 'import json,sys; assert json.load(sys.stdin)["plan"]["registration"] == "automatic"'
  test ! -d modules
  forest generate resource Order --pagination --validation --tests
  cat > wiring_test.go <<'GO'
package main

import (
    "net/http/httptest"
    "testing"
)

func TestGeneratedWiring(t *testing.T) {
    h := newRouter()
    for _, path := range []string{"/hello", "/orders"} {
        w := httptest.NewRecorder()
        h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
        if w.Code != 200 { t.Errorf("%s returned %d", path, w.Code) }
    }
}
GO
  go test -race ./...
)

# Exercise the exact public path a reader gets, without local replacements.
grep -Fq "go install github.com/nuulabhq/goforest/cmd/forest@$version" "$root/docs/content/01-getting-started.md"
go install "github.com/nuulabhq/goforest/cmd/forest@$version"
for kind in api minimal mcp; do
  app="published-$kind"
  forest new "$app" --starter "$kind" --module "example.com/$app" --verify
  (
    cd "$app"
    test "$(go list -m -f '{{.Version}}{{if .Replace}} (replaced){{end}}' github.com/nuulabhq/goforest)" = "$version"
  )
done
