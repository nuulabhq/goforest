package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

const frameworkPath = "github.com/nuulabhq/goforest"
const frontendBuildCommand = "(cd web && pnpm install && pnpm build)"

// projectContext is also the output schema for the read-only forest_context MCP
// tool. Only validated identifiers and fixed labels cross this boundary.
type projectContext struct {
	NextCursor string   `json:"next_cursor,omitempty"`
	Partial    []string `json:"partial,omitempty"`
	taskPage   *taskPage

	Locations        []string    `json:"locations,omitempty" jsonschema:"Brief task results as file:start-end symbol"`
	Workspace        bool        `json:"workspace,omitempty" jsonschema:"Go workspace may override declared versions"`
	Matches          []taskMatch `json:"matches,omitempty"`
	MatchCount       int         `json:"match_count,omitempty"`
	Snapshot         string      `json:"snapshot,omitempty"`
	Changed          []string    `json:"changed,omitempty"`
	Removed          []string    `json:"removed,omitempty"`
	Unchanged        bool        `json:"unchanged,omitempty"`
	SchemaVersion    int         `json:"schema_version"`
	Module           string      `json:"module"`
	GoVersion        string      `json:"go_version,omitempty"`
	ForestVersion    string      `json:"forest_version,omitempty" jsonschema:"Declared Forest requirement in go.mod, before replacements or workspace overrides"`
	ForestReplaced   bool        `json:"forest_replaced" jsonschema:"go.mod contains a Forest replace directive. Its target stays private."`
	Kind             string      `json:"kind,omitempty" jsonschema:"api, mcp, framework or go as inferred from the root package"`
	Features         []string    `json:"features,omitzero" jsonschema:"Features inferred from known source files and imports"`
	Modules          []string    `json:"modules,omitzero" jsonschema:"Go source directories directly under modules, including unregistered packages"`
	InternalPackages []string    `json:"internal_packages,omitempty" jsonschema:"Go source directories directly under internal"`
	Files            []string    `json:"files,omitzero" jsonschema:"Known project files, relative to the module root"`
	Commands         []string    `json:"commands,omitzero" jsonschema:"Suggested commands for a trusted project. None have been run."`
	Truncated        bool        `json:"truncated" jsonschema:"A size or directory limit prevented full inspection"`
}

func newContextCmd() *cobra.Command {
	var asJSON, agents, brief bool
	var task, scope, cursor string
	var budget int
	cmd := &cobra.Command{
		Use: "context", Short: "Summarize a Forest project for a coding agent",
		Long: "Run at a Go module root. Infer features from known source files, list module directories and suggest commands. No project code is executed. Environment files are ignored.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			if err := checkBudget(budget); err != nil {
				return err
			}
			if task == "" && (scope != "" || cursor != "" || brief) {
				return errors.New("--scope, --cursor and --brief require --task")
			}
			if task != "" && agents {
				return errors.New("refresh AGENTS.md separately from a task search")
			}
			p, err := inspectContext(".", brief)
			if err != nil {
				return err
			}
			if agents {
				if err := syncAgentNotes(".", p); err != nil {
					return err
				}
			}
			if task != "" {
				if err := p.focusPage(cmd.Context(), ".", task, scope, cursor); err != nil {
					return err
				}
				defaultBudget := p.formatTask(brief)
				if !cmd.Flags().Changed("budget") {
					budget = defaultBudget
				}
			}
			p.limit(budget)
			out := cmd.OutOrStdout()
			if asJSON || budget > 0 || task != "" {
				return json.NewEncoder(out).Encode(p)
			}
			fmt.Fprintf(out, "%s (%s)\n", p.Module, p.Kind)
			if p.GoVersion != "" {
				fmt.Fprintln(out, "Go", p.GoVersion)
			}
			if p.ForestVersion != "" {
				fmt.Fprintln(out, "Forest requirement", p.ForestVersion)
			}
			if p.ForestReplaced {
				fmt.Fprintln(out, "Check the Forest replacement in go.mod before choosing API documentation.")
			}
			for _, group := range []struct {
				heading string
				rows    []string
			}{
				{"Detected features", p.Features}, {"Module directories", p.Modules}, {"Internal packages", p.InternalPackages}, {"Project files", p.Files}, {"Suggested commands", p.Commands},
			} {
				if len(group.rows) == 0 {
					continue
				}
				fmt.Fprintln(out, group.heading)
				for _, v := range group.rows {
					fmt.Fprintln(out, "  "+v)
				}
			}
			if p.Truncated {
				fmt.Fprintln(out, "Some sources exceeded the inspection limits.")
			}
			return nil
		},
	}
	addBudget(cmd, &budget)
	cmd.Flags().BoolVar(&brief, "brief", false, "Return only ranked file:line-range symbols and task metadata (default budget 180)")
	cmd.Flags().StringVar(&scope, "scope", "", "Limit task search to this module-relative package subtree")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Continue the same task and scope using next_cursor")
	cmd.Flags().StringVar(&task, "task", "", "Find matching declarations, guards and tests (JSON, default budget 500)")
	cmd.Flags().BoolVar(&agents, "agents", false, "Refresh the managed project summary in AGENTS.md, preserving authored text")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Write a machine-readable project summary")
	return cmd
}

var goDirective = regexp.MustCompile(`^[0-9]+\.[0-9]+(\.[0-9]+)?$`)
var forestRequirement = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+incompatible)?$`)

func (p *projectContext) readModule(data []byte) error {
	// Never echo raw lines, comments, dependency/replacement URLs or parse errors.
	block := ""
	for line := range strings.SplitSeq(string(data), "\n") {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if fields[0] == ")" {
			block = ""
			continue
		}
		if len(fields) == 2 && fields[1] == "(" {
			block = fields[0]
			continue
		}
		if block != "" {
			fields = append([]string{block}, fields...)
		}
		if len(fields) >= 3 && strings.Trim(fields[1], "\"") == frameworkPath {
			switch fields[0] {
			case "require":
				if len(fields[2]) <= 128 && forestRequirement.MatchString(fields[2]) {
					p.ForestVersion = fields[2]
				}
			case "replace":
				p.ForestReplaced = true
			}
		}
		if len(fields) != 2 {
			continue
		}
		switch fields[0] {
		case "module":
			path := fields[1]
			if q, err := strconv.Unquote(path); err == nil {
				path = q
			}
			if p.Module != "" || path != frameworkPath && checkModulePath(path) != nil {
				return errors.New("unsupported module path in go.mod")
			}
			p.Module = path
		case "go":
			if len(fields[1]) <= 20 && goDirective.MatchString(fields[1]) {
				p.GoVersion = fields[1]
			}
		}
	}
	if p.Module == "" {
		return errors.New("expected a module directive in go.mod")
	}
	return nil
}

// Keep both the CLI and MCP inspection bounded. Never open a path supplied by a
// manifest. Root contains concurrent path changes and Lstat rejects symlinks.
const contextSourceLimit = 256 << 10

func regularPath(root *os.Root, path string) bool {
	for parent := filepath.Dir(path); parent != "."; parent = filepath.Dir(parent) {
		info, err := root.Lstat(parent)
		if err != nil || !info.IsDir() {
			return false
		}
	}
	info, err := root.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func (p *projectContext) source(root *os.Root, path string) []byte {
	f, err := root.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, contextSourceLimit+1))
	if len(b) > contextSourceLimit {
		p.Truncated = true
		return nil
	}
	if err != nil {
		return nil
	}
	return b
}

func inspectProject(dir string) (projectContext, error) {
	return inspectContext(dir, false)
}

// Brief task queries need the manifest and the scoped scan only. Avoid a
// second scan of unrelated feature directories just to discard their summary.
func inspectContext(dir string, brief bool) (projectContext, error) {
	p := projectContext{SchemaVersion: 1, Kind: "go", Modules: []string{}, Files: []string{}}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return p, errors.New("expected a project directory without symlinks")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return p, errors.New("cannot open project directory")
	}
	defer root.Close()
	if !regularPath(root, "go.mod") {
		return p, errors.New("run forest context at a Go module root with a regular go.mod")
	}
	mod := p.source(root, "go.mod")
	if mod == nil {
		return p, errors.New("cannot inspect go.mod, it must be readable and at most 256 KiB")
	}
	if err := p.readModule(mod); err != nil {
		return p, err
	}

	if brief {
		p.Kind, p.Modules, p.Files = "", nil, nil
		p.Workspace = apiWorkspace(dir)
		return p, nil
	}

	files := map[string]bool{}
	for _, path := range []string{
		"AGENTS.md", "README.md", "go.mod", "go.sum", "main.go", "routes.go", "feature.go", "handlers.go", "api_test.go", "tools.go", "tools_test.go",
		"auth.go", "auth_test.go", "database.go", "migrations.go", "console.go", "jobs.go", "scheduler.go",
		"website.go", "web/index.html", "web/src/react.jsx", "web/src/vue.js", "web/src/request.js", "web/package.json",
		"web/src/App.nox", "web/src/forest.schema.json", "web/noxid.js", "web/vite.config.js",
		"Dockerfile", "compose.yaml", "cmd/forest/main.go",
		".github/workflows/forest-railway.yml", ".github/workflows/forest-render.yml", ".github/workflows/forest-betterstack.yml",
	} {
		if regularPath(root, path) {
			files[path] = true
			p.Files = append(p.Files, path)
		}
	}
	features := map[string]bool{}
	for path, label := range map[string]string{
		"console.go": "console", "scheduler.go": "scheduler", "jobs.go": "jobs", "migrations.go": "migrations",
		"web/src/react.jsx": "react", "web/src/vue.js": "vue", "web/src/App.nox": "noxid",
		"Dockerfile": "docker", "compose.yaml": "compose",
		".github/workflows/forest-railway.yml": "railway", ".github/workflows/forest-render.yml": "render", ".github/workflows/forest-betterstack.yml": "betterstack",
	} {
		if files[path] {
			features[label] = true
		}
	}
	bundled := features["react"] || features["vue"] || features["noxid"]
	if files["web/index.html"] && !bundled {
		features["html"] = true
	}
	for _, path := range []string{"main.go", "routes.go", "feature.go", "handlers.go", "database.go", "auth.go", "tools.go"} {
		if !files[path] {
			continue
		}
		src := p.source(root, path)
		if src != nil {
			detectFeatures(path, src, features)
		}
	}
	switch {
	case p.Module == frameworkPath:
		p.Kind = "framework"
		// A framework checkout has no application main.go. Give an agent
		// concrete entry points instead of inferring only the Dockerfile.
		for _, path := range []string{
			"app.go", "module.go", "pipeline.go", "agent/agent.go", "ai/tracing.go",
			"aitrace/aitrace.go", "eval/eval.go", "gateway/routed.go", "mcp/server.go",
			"memory/memory.go", "orm/dialect.go", "queue/queue.go", "rag/rag.go",
			"tools/tools.go", "trace/trace.go", "trajectdb/client.go", "workflow/workflow.go",
		} {
			if regularPath(root, path) {
				p.Files = append(p.Files, path)
				if pkg, _, ok := strings.Cut(path, "/"); ok {
					features[pkg] = true
				}
			}
		}
	case features["http"]:
		p.Kind = "api"
	case features["mcp"]:
		p.Kind = "mcp"
	}
	p.Modules = p.sourceDirs(root, "modules", nil)
	if p.Kind == "api" || p.Kind == "mcp" {
		p.InternalPackages = p.sourceDirs(root, "internal", features)
	}
	p.Features = make([]string, 0, len(features))
	for feature := range features {
		p.Features = append(p.Features, feature)
	}
	slices.Sort(p.Features)
	if p.Kind == "api" || p.Kind == "mcp" {
		p.Commands = append(p.Commands, "forest doctor --json")
	}
	if !files["go.sum"] && (p.Kind == "api" || p.Kind == "mcp") {
		p.Commands = append(p.Commands, "go mod tidy")
	}
	if files["web/package.json"] && bundled {
		p.Commands = append(p.Commands, frontendBuildCommand)
	}
	if p.Kind == "api" {
		p.Commands = append(p.Commands, "forest routes")
	}
	p.Commands = append(p.Commands, "go test ./...")
	if p.Kind == "framework" && files["cmd/forest/main.go"] {
		p.Commands = append(p.Commands, "go build -o bin/forest ./cmd/forest", "./bin/forest traces demo")
	}
	if files["main.go"] && (p.Kind == "api" || p.Kind == "mcp") {
		p.Commands = append(p.Commands, "go run .")
	}
	return p, nil
}

// Export a fixed vocabulary only. Imports, arbitrary identifiers, string literals,
// comments and syntax errors from application code stay local.
func detectFeatures(path string, src []byte, features map[string]bool) {
	f, _ := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if f == nil {
		return
	}
	aliases := map[string]string{}
	for _, imp := range f.Imports {
		pkg, _ := strconv.Unquote(imp.Path.Value)
		name := filepath.Base(pkg)
		if pkg == frameworkPath {
			name = "forest"
		}
		if imp.Name != nil {
			name = imp.Name.Name
		}
		aliases[name] = pkg
		switch pkg {
		case "modernc.org/sqlite":
			features["sqlite"] = true
		case "github.com/go-sql-driver/mysql":
			features["mysql"] = true
		case "github.com/jackc/pgx/v5/stdlib":
			features["postgres"] = true
		case frameworkPath + "/orm":
			features["forest-orm"] = true
		case frameworkPath + "/ai", frameworkPath + "/agent", frameworkPath + "/trace", frameworkPath + "/queue", frameworkPath + "/workflow", frameworkPath + "/trajectdb", frameworkPath + "/aitrace", frameworkPath + "/eval":
			features[strings.TrimPrefix(pkg, frameworkPath+"/")] = true
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		switch aliases[id.Name] {
		case frameworkPath:
			switch sel.Sel.Name {
			case "New", "NewModule", "Router":
				features["http"] = true
			case "WithOpenAPI":
				features["openapi"] = true
			}
		case frameworkPath + "/mcp":
			switch sel.Sel.Name {
			case "NewServer", "NewGatewayServer", "AddTool", "AddToolWithContext":
				features["mcp"] = true
			}
		case frameworkPath + "/auth":
			switch sel.Sel.Name {
			case "JWTGuard", "NewJWT":
				features["jwt"] = true
			case "APIKeyGuard":
				features["api-key"] = true
			}
		case "database/sql":
			if (path == "database.go" || strings.HasPrefix(path, "internal/")) && (sel.Sel.Name == "Open" || sel.Sel.Name == "OpenDB") && !features["forest-orm"] {
				features["database/sql"] = true
			}
		}
		return true
	})
}

// Discover direct feature packages only. For internal packages also inspect
// source imports so an app can keep its database and other wiring out of main.
func (p *projectContext) sourceDirs(root *os.Root, parent string, features map[string]bool) []string {
	dirs := []string{}
	info, err := root.Lstat(parent)
	if err != nil || !info.IsDir() {
		return dirs
	}
	dir, err := root.Open(parent)
	if err != nil {
		return dirs
	}
	defer dir.Close()
	const maxEntries = 1024
	const maxModules = 128
	remaining, budget := 512, 8<<20
	entries, _ := dir.ReadDir(maxEntries + 1)
	if len(entries) > maxEntries {
		entries = entries[:maxEntries]
		p.Truncated = true
	}
	for _, e := range entries {
		if !e.IsDir() || !projectName.MatchString(e.Name()) || !filepath.IsLocal(e.Name()) {
			continue
		}
		path := parent + "/" + e.Name()
		if regularPath(root, path+"/go.mod") {
			continue
		}
		sub, err := root.Open(path)
		if err != nil {
			continue
		}
		children, _ := sub.ReadDir(129)
		sub.Close()
		if len(children) > 128 {
			p.Truncated = true
			children = children[:128]
		}
		found := false
		for _, child := range children {
			name := child.Name()
			rel := path + "/" + name
			if !doctorFilename.MatchString(name) || strings.HasSuffix(name, "_test.go") || !regularPath(root, rel) {
				continue
			}
			if !found {
				dirs = append(dirs, path)
				found = true
			}
			if features == nil {
				break
			}
			if remaining == 0 || budget <= 0 {
				p.Truncated = true
				break
			}
			remaining--
			src := p.source(root, rel)
			budget -= len(src)
			if src == nil || budget < 0 {
				p.Truncated = true
				continue
			}
			detectFeatures(rel, src, features)
		}
	}
	slices.Sort(dirs)
	if len(dirs) > maxModules {
		dirs = dirs[:maxModules]
		p.Truncated = true
	}
	return dirs
}
