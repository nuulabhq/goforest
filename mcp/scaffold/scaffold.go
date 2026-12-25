// Package scaffold generates a ready-to-run MCP server project built on
// mcp. `forest mcp new <name>` uses it.
package scaffold

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"text/template"

	"github.com/nuulabhq/goforest/version"
)

// Options describe the project to generate.
type Options struct {
	// Name is the server and directory name, e.g. "weather-mcp".
	Name string
	// Module is the Go module path. Defaults to Name.
	Module string
	// Description is used in the README and server instructions.
	Description string
}

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,62}$`)

// ValidateName checks a server name before rendering or writing a starter.
func ValidateName(name string) error {
	if !namePattern.MatchString(name) {
		return fmt.Errorf("scaffold: invalid name %q (use 2–63 lowercase letters, digits or dashes, starting with a letter)", name)
	}
	return nil
}

// Files renders the project as a map of relative path → contents.
func Files(o Options) (map[string]string, error) {
	if err := ValidateName(o.Name); err != nil {
		return nil, err
	}
	if o.Module == "" {
		o.Module = o.Name
	}
	if o.Description == "" {
		o.Description = "An MCP server built with Forest."
	}
	files := map[string]string{}
	for path, tmpl := range templates {
		t, err := template.New(path).Delims("[[", "]]").Parse(tmpl)
		if err != nil {
			return nil, err
		}
		var buf bytes.Buffer
		if err := t.Execute(&buf, o); err != nil {
			return nil, err
		}
		files[path] = buf.String()
	}
	return files, nil
}

// Write generates the project into dir, which must not exist or be empty.
// It returns the written paths, sorted.
func Write(dir string, o Options) ([]string, error) {
	files, err := Files(o)
	if err != nil {
		return nil, err
	}
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		return nil, fmt.Errorf("scaffold: %s is not empty", dir)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(full, []byte(files[p]), 0o644); err != nil {
			return nil, err
		}
	}
	return paths, nil
}

// Title converts "weather-mcp" to "Weather MCP".
func Title(name string) string {
	parts := strings.Split(name, "-")
	for i, p := range parts {
		if p == "mcp" || p == "api" {
			parts[i] = strings.ToUpper(p)
		} else if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

var templates = map[string]string{
	"go.mod": `module [[.Module]]

go 1.26.0

require github.com/nuulabhq/goforest v` + version.Dependency() + `
`,

	"main.go": `// Command [[.Name]] is an MCP server. Run it over stdio for local clients
// (Claude Desktop, Claude Code, Cursor, Codex) or over HTTP for remote ones
// (the OpenAI Responses API, Claude connectors):
//
//	go run .                 # stdio
//	go run . -http :3333     # Streamable HTTP at http://localhost:3333/mcp
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"

	"github.com/nuulabhq/goforest/mcp"
)

func main() {
	addr := flag.String("http", "", "serve Streamable HTTP on this address instead of stdio")
	flag.Parse()

	srv := mcp.NewServer("[[.Name]]", "0.1.0", &mcp.ServerOptions{
		Instructions: "[[.Description]]",
	})
	registerTools(srv)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if *addr == "" {
		// stdout carries the protocol: log to stderr only.
		log.SetOutput(os.Stderr)
		if err := srv.ServeStdio(ctx); err != nil {
			log.Fatal(err)
		}
		return
	}

	mux := http.NewServeMux()
	mux.Handle("/mcp", srv.Handler(&mcp.HTTPOptions{BearerToken: os.Getenv("MCP_TOKEN")}))
	log.Printf("[[.Name]] serving /mcp on %s", *addr)
	server := &http.Server{Addr: *addr, Handler: mux}
	go func() {
		<-ctx.Done()
		_ = server.Close()
	}()
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
`,

	"tools.go": `package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/nuulabhq/goforest/mcp"
)

// Inputs and outputs are plain structs: the JSON schema is inferred from the
// json and jsonschema tags, arguments are validated, and outputs are returned
// as structured content.

type greetInput struct {
	Name string ` + "`json:\"name\" jsonschema:\"who to greet\"`" + `
}

type greetOutput struct {
	Message string ` + "`json:\"message\"`" + `
}

type wordCountInput struct {
	Text string ` + "`json:\"text\" jsonschema:\"text to analyze\"`" + `
}

type wordCountOutput struct {
	Words      int ` + "`json:\"words\"`" + `
	Characters int ` + "`json:\"characters\"`" + `
}

func registerTools(srv *mcp.Server) {
	mcp.AddTool(srv, "greet", "Greet someone by name.",
		func(ctx context.Context, in greetInput) (greetOutput, error) {
			if strings.TrimSpace(in.Name) == "" {
				return greetOutput{}, fmt.Errorf("name is required")
			}
			return greetOutput{Message: "Hello, " + in.Name + "!"}, nil
		}, mcp.ReadOnly())

	mcp.AddTool(srv, "word_count", "Count words and characters in text.",
		func(ctx context.Context, in wordCountInput) (wordCountOutput, error) {
			return wordCountOutput{Words: len(strings.Fields(in.Text)), Characters: len([]rune(in.Text))}, nil
		}, mcp.ReadOnly())
}
`,

	"tools_test.go": `package main

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/nuulabhq/goforest/mcp"
)

func TestTools(t *testing.T) {
	srv := mcp.NewServer("test", "0", nil)
	registerTools(srv)
	ts := httptest.NewServer(srv.Handler(nil))
	defer ts.Close()

	c, err := mcp.Connect(context.Background(), mcp.ServerConfig{Name: "test", URL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	res, err := c.CallTool(context.Background(), "word_count", map[string]any{"text": "hello MCP world"})
	if err != nil || string(res.JSON()) != ` + "`" + `{"characters":15,"words":3}` + "`" + ` {
		t.Fatalf("word_count = %s, %v", res.JSON(), err)
	}
}
`,

	"AGENTS.md": `# Working on [[.Name]]

After changing the module layout, run forest context --agents to refresh the managed summary.

This Go 1.26+ project exposes Forest MCP tools. Run forest context --json from the project root to inspect its structure without launching the server.

Run forest doctor --json to check the module and source. Use forest api mcp.AddTool --json to verify the tool signature against the declared dependency. Check replacements or workspace overrides before selecting a version.

## Add a tool

- Start with registerTools in tools.go. Define JSON-tagged input and output types, describe each argument and validate inputs before any side effect.
- Keep names and schemas compatible with existing clients. Use mcp.ReadOnly() only for operations that leave state unchanged.
- Test the tool in tools_test.go with a local client. Cover valid input, invalid input and downstream failures. Keep credentials and raw private data out of fixtures and logs.

## Test and run

- Run go mod tidy after dependency changes, format changed files with gofmt and run go test ./...
- Run go run . for stdio. Keep stdout exclusively for protocol messages. Send logs to stderr.
- For local HTTP use go run . -http 127.0.0.1:3333 and connect to /mcp. Set MCP_TOKEN in the server environment to require a bearer token. Use HTTPS and authentication when hosting remotely.
- Rebuild with go build -o bin/[[.Name]] . after changes if your client launches the binary.
`,

	"README.md": `# [[.Name]]

[[.Description]]

Built with [Forest](https://github.com/nuulabhq/goforest)'s ` + "`mcp`" + ` package.

## Run

` + "```bash" + `
go mod tidy
go test ./...
go build -o bin/[[.Name]] .
go run .              # stdio
go run . -http 127.0.0.1:3333  # http://127.0.0.1:3333/mcp (set MCP_TOKEN to require a bearer token)
` + "```" + `

## Connect a client

Choose one transport. The stdio examples launch the compiled binary directly. Replace /absolute/path/to/bin/[[.Name]] with its full path on your machine.

**Claude Code**

` + "```bash" + `
claude mcp add [[.Name]] -- /absolute/path/to/bin/[[.Name]]
` + "```" + `

**Claude Desktop / Cursor** (` + "`mcpServers`" + ` in the client's config)

` + "```json" + `
{
  "mcpServers": {
    "[[.Name]]": { "command": "/absolute/path/to/bin/[[.Name]]" }
  }
}
` + "```" + `

**Codex** (` + "`~/.codex/config.toml`" + `)

` + "```toml" + `
[mcp_servers.[[.Name]]]
command = "/absolute/path/to/bin/[[.Name]]"
` + "```" + `

**OpenAI Responses API** (remote; deploy with ` + "`-http`" + ` behind HTTPS)

` + "```json" + `
{ "type": "mcp", "server_label": "[[.Name]]", "server_url": "https://your-host/mcp" }
` + "```" + `

**Forest** (from a Go application with a context named ctx)

` + "```go" + `
client, err := mcp.Connect(ctx, mcp.ServerConfig{
    Name: "[[.Name]]",
    Command: "/absolute/path/to/bin/[[.Name]]",
})
if err != nil { return err }
defer client.Close()
` + "```" + `

## Add a tool

Edit ` + "`tools.go`" + `: define input/output structs and call ` + "`mcp.AddTool`" + `.
`,

	".gitignore": `/[[.Name]]
/bin/
*.test
.env
._*
`,

	"Dockerfile": `FROM golang:1.26-alpine AS build
WORKDIR /src
COPY . .
RUN go mod tidy && CGO_ENABLED=0 go build -o /out/server .

FROM gcr.io/distroless/static-debian12
COPY --from=build /out/server /server
EXPOSE 3333
ENTRYPOINT ["/server", "-http", ":3333"]
`,
}
