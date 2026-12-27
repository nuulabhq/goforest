package main

import (
	"bytes"
	"crypto/rand"
	"embed"
	"fmt"
	"go/format"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"text/template"

	"github.com/spf13/cobra"
	"golang.org/x/mod/modfile"

	"github.com/nuulabhq/goforest/mcp/scaffold"
	"github.com/nuulabhq/goforest/version"
)

const defaultHTTPPort = 8080

//go:embed templates/app/* templates/web/*
var starterTemplates embed.FS

type projectOptions struct {
	Name, Module, Starter, Database, ORM, Auth, Frontend string
	Port                                                 int
	Docker                                               bool
}

func defaults() projectOptions {
	return projectOptions{Starter: "api", Database: "none", ORM: "forest", Auth: "none", Frontend: "none", Port: defaultHTTPPort}
}

func (p projectOptions) Title() string { return toPascal(p.Name) }

func newProjectCmd() *cobra.Command {
	opts := defaults()
	cmd := &cobra.Command{
		Use:     "new [name]",
		Short:   "Build an HTTP application or an MCP server, interactively or from flags",
		Long:    "Run forest new for guided setup. Supply a name for noninteractive generation.\nChoose a new project directory. Existing files are never replaced.",
		Example: "  forest new\n  forest new ranger-api --module example.org/team/ranger-api\n  forest new camp --database sqlite --auth jwt --frontend html --docker\n  forest new grove --frontend noxid --verify",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			if len(args) == 0 {
				return runNewWizard(cmd, opts)
			}
			name := args[0]
			opts.Name = filepath.Base(name)
			if opts.Module == "" {
				opts.Module = opts.Name
			}
			return opts.create(cmd, name, false)
		},
	}
	f := cmd.Flags()
	f.String("forest-dir", "", "Develop against a trusted local Forest checkout using a go.mod replacement")
	f.Bool("verify", false, "Install dependencies and run the generated tests in the new project")
	f.Bool("dry-run", false, "List the files the starter would create without writing or running anything")
	cmd.MarkFlagsMutuallyExclusive("dry-run", "verify")
	f.StringVar(&opts.Module, "module", "", "Go module path (defaults to the project name)")
	f.StringVar(&opts.Starter, "starter", "api", "Starter (api, minimal or mcp)")
	f.IntVar(&opts.Port, "port", opts.Port, "HTTP port")
	f.StringVar(&opts.Database, "database", opts.Database, "Database (none, sqlite, postgres, mysql)")
	f.StringVar(&opts.ORM, "orm", opts.ORM, "Query layer for the selected database (forest or sql)")
	f.StringVar(&opts.Auth, "auth", opts.Auth, "Credentials for /api/me (none, jwt, api-key)")
	f.StringVar(&opts.Frontend, "frontend", opts.Frontend, "Web UI (none, html, vue, react, noxid)")
	f.BoolVar(&opts.Docker, "docker", false, "Include a Dockerfile and Compose deployment")
	return cmd
}

func (p projectOptions) validate(cmd *cobra.Command) error {
	if err := checkModulePath(p.Module); err != nil {
		return err
	}
	switch p.Starter {
	case "mcp":
		for _, key := range []string{"database", "orm", "port", "auth", "frontend", "docker"} {
			if cmd.Flags().Changed(key) {
				return fmt.Errorf("--%s is only for HTTP applications", key)
			}
		}
		return scaffold.ValidateName(p.Name)
	case "minimal":
		for _, key := range []string{"database", "orm", "auth", "frontend", "docker"} {
			if cmd.Flags().Changed(key) {
				return fmt.Errorf("--%s requires the api starter", key)
			}
		}
	case "api":
	default:
		return fmt.Errorf("choose --starter api, minimal or mcp")
	}
	if !projectName.MatchString(p.Name) || !filepath.IsLocal(p.Name) {
		return fmt.Errorf("invalid project name %q", p.Name)
	}
	if p.Port < 1 || p.Port > 65535 {
		return fmt.Errorf("enter a port from 1 to 65535")
	}
	if p.Database == "none" && cmd.Flags().Changed("orm") {
		return fmt.Errorf("--orm requires --database sqlite, postgres or mysql")
	}
	for _, field := range p.choices() {
		if !slices.Contains(field.options, *field.value) {
			return fmt.Errorf("--%s must be one of %s", field.key, strings.Join(field.options, ", "))
		}
	}
	return nil
}

func (p projectOptions) create(cmd *cobra.Command, dir string, wizard bool) error {
	if err := p.validate(cmd); err != nil {
		return err
	}
	var files map[string]string
	var err error
	if p.Starter == "mcp" {
		files, err = scaffold.Files(scaffold.Options{Name: p.Name, Module: p.Module})
	} else {
		files, err = p.apiFiles()
	}
	if err != nil {
		return err
	}
	if source, _ := cmd.Flags().GetString("forest-dir"); source != "" {
		abs, err := filepath.Abs(source)
		if err != nil {
			return err
		}
		root, err := openAPIRoot(abs)
		if err != nil {
			return err
		}
		root.Close()
		mod, err := modfile.Parse("go.mod", []byte(files["go.mod"]), nil)
		if err != nil {
			return err
		}
		if err := mod.AddReplace(frameworkPath, "", abs, ""); err != nil {
			return err
		}
		data, err := mod.Format()
		if err != nil {
			return err
		}
		files["go.mod"] = string(data)
	}
	out := cmd.OutOrStdout()
	if preview, _ := cmd.Flags().GetBool("dry-run"); preview {
		for _, path := range slices.Sorted(maps.Keys(files)) {
			fmt.Fprintln(out, filepath.Join(dir, path))
		}
		return nil
	}
	verify, _ := cmd.Flags().GetBool("verify")
	if err := writeStarter(dir, files, wizard); err != nil {
		return err
	}
	if verify {
		steps := [][]string{{"go", "mod", "tidy"}}
		if p.HasBundle() {
			steps = append(steps, []string{"pnpm", "--dir", "web", "install"})
			if p.Frontend == "noxid" {
				steps = append(steps, []string{"pnpm", "--dir", "web", "check"})
			}
			steps = append(steps, []string{"pnpm", "--dir", "web", "build"})
		}
		steps = append(steps, []string{"go", "test", "-mod=readonly", "./..."})
		for _, step := range steps {
			child := exec.CommandContext(cmd.Context(), step[0], step[1:]...)
			child.Dir = dir
			child.Env = append(child.Environ(), "GOWORK=off")
			child.Stdout, child.Stderr = out, cmd.ErrOrStderr()
			if err := child.Run(); err != nil {
				return fmt.Errorf("project saved in %q, %s failed: %w", dir, strings.Join(step, " "), err)
			}
		}
		fmt.Fprintf(out, "Created and tested %q. Run cd %q and go run .\n", p.Name, dir)
		return nil
	}
	fmt.Fprintf(out, "🌲 Created Forest project %q\n\nNext steps:\n  cd %q\n  go mod tidy\n", p.Name, dir)
	if p.Starter == "mcp" {
		fmt.Fprintln(out, "  go test ./...\n  go run .  # stdio\n\nFor HTTP, run go run . -http :3333")
		return nil
	}
	if p.Starter == "minimal" {
		fmt.Fprintf(out, "  go test ./...\n  go run .\n\nVisit http://localhost:%d/hello\n", p.Port)
		return nil
	}
	if p.HasBundle() {
		if p.Frontend == "noxid" {
			fmt.Fprintln(out, "  # Use Node 24+, pnpm and a Noxid compiler with FOREST support on PATH or via NOXID_BIN or NOXID_DIR.")
		}
		fmt.Fprintln(out, "  (cd web && pnpm install && pnpm build)")
	}
	if p.Database != "none" {
		if p.Database != "sqlite" {
			fmt.Fprintln(out, "  # Set DATABASE_URL for your "+p.Database+" database first.")
		}
		fmt.Fprintln(out, "  go run . migrate\n  go run . seed")
	}
	fmt.Fprintln(out, "  go test ./...\n  go run .")
	if p.Auth != "none" {
		fmt.Fprintln(out, "\nLocal credentials are in .env. Keep this file private.")
	}
	if p.Frontend != "none" {
		fmt.Fprintf(out, "\nHome:     http://localhost:%d/", p.Port)
	}
	fmt.Fprintf(out, "\nDocs UI:  http://localhost:%d/docs\nOpenAPI:  http://localhost:%d/openapi.json\nHealth:   http://localhost:%d/health\n", p.Port, p.Port, p.Port)
	return nil
}

func (p projectOptions) HasBundle() bool {
	return p.Frontend == "vue" || p.Frontend == "react" || p.Frontend == "noxid"
}

func (p projectOptions) apiFiles() (map[string]string, error) {
	files := consoleStarterFiles()
	files["go.mod"] = fmt.Sprintf("module %s\n\ngo 1.26.0\n\nrequire github.com/nuulabhq/goforest v%s\n", p.Module, version.Dependency())
	files[".gitignore"] = ".env\n.env.*\n!.env.example\n*.db*\n.forest/\nweb/node_modules/\nweb/assets/app.js\nbin/\n"
	files[".env.example"] = fmt.Sprintf("PORT=%d\n", p.Port)
	if p.Database != "none" {
		drivers := map[string]string{"sqlite": "modernc.org/sqlite v1.64.0", "postgres": "github.com/jackc/pgx/v5 v5.13.0", "mysql": "github.com/go-sql-driver/mysql v1.11.0"}
		files["go.mod"] += "require " + drivers[p.Database] + "\n"
		dbFiles, err := dataStarterFiles(p.Database, p.ORM)
		if err != nil {
			return nil, err
		}
		maps.Copy(files, dbFiles)
		files[".env.example"] += "DATABASE_URL=\n"
	}
	sources := map[string]string{
		"main.go":                      "main.go.tmpl",
		"api_test.go":                  "api_test.go.tmpl",
		"modules/greeting/greeting.go": "greeting.go.tmpl",
		"README.md":                    "readme.tmpl",
		"AGENTS.md":                    "agents.tmpl",
	}
	if p.Frontend != "none" {
		sources["website.go"] = "website.go.tmpl"
	}
	if p.Starter == "minimal" {
		files = map[string]string{"go.mod": files["go.mod"], ".gitignore": files[".gitignore"],
			"README.md": fmt.Sprintf("# %s\n\nRun `go mod tidy`, `go test ./...` and `go run .`. Visit http://localhost:%d/hello. Override the port with `PORT`.\n", p.Name, p.Port),
			"AGENTS.md": "# HTTP service\n\nRegister standard net/http handlers in newRouter in main.go. Cover changes with httptest in main_test.go. Edit known Go files directly. Otherwise choose `forest context --task \"<change>\" --brief` or `forest_context` with `brief=true`. For new CRUD preview `forest g resource Order --validation --pagination --tests --dry-run`. The default resource is public and in memory. Test trusted code once with `forest test --agent` or `forest_test` (race detection enabled). Use `forest context --agents` after changing the layout.\n"}
		sources = map[string]string{"main.go": "minimal.go.tmpl", "main_test.go": "minimal_test.go.tmpl"}
	}
	if p.Auth != "none" {
		sources["auth.go"] = "auth.go.tmpl"
		sources["auth_test.go"] = "auth_test.go.tmpl"
		if p.Auth == "jwt" {
			files[".env.example"] += "LOGIN_USER=timber\nLOGIN_PASSWORD=\nJWT_SECRET=\n"
			files[".env"] = "LOGIN_USER=timber\nLOGIN_PASSWORD=" + rand.Text() + "\nJWT_SECRET=" + rand.Text() + rand.Text() + "\n"
		} else {
			files[".env.example"] += "API_KEY=\n"
			files[".env"] = "API_KEY=" + rand.Text() + rand.Text() + "\n"
		}
	}
	for dst, src := range sources {
		raw, err := starterTemplates.ReadFile("templates/app/" + src)
		if err != nil {
			return nil, err
		}
		tmpl, err := template.New(src).Parse(string(raw))
		if err != nil {
			return nil, err
		}
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, p); err != nil {
			return nil, err
		}
		files[dst] = buf.String()
	}
	if p.Frontend != "none" {
		if err := p.addFrontend(files); err != nil {
			return nil, err
		}
	}
	if p.Docker {
		maps.Copy(files, p.deploymentFiles())
	}
	for path, content := range files {
		if strings.HasSuffix(path, ".go") {
			formatted, err := format.Source([]byte(content))
			if err != nil {
				return nil, fmt.Errorf("invalid %s template: %w", path, err)
			}
			files[path] = string(formatted)
		}
	}
	return files, nil
}

func writeStarter(dir string, files map[string]string, wizard bool) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		if wizard || !os.IsExist(err) {
			return fmt.Errorf("need a new project directory: %w", err)
		}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("%s is not a project directory", dir)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			return fmt.Errorf("project directory %s must be empty", dir)
		}
	}
	return writeNewFiles(dir, files)
}

// Refuse to overwrite user code, including when two generators run concurrently.
func writeNewFiles(dir string, files map[string]string) error {
	paths := slices.Sorted(maps.Keys(files))
	if err := checkNewFiles(dir, paths, os.Lstat); err != nil {
		return err
	}
	for _, rel := range paths {
		dst := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if rel == ".env" {
			mode = 0o600
		}
		f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		_, err = f.WriteString(files[rel])
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func checkNewFiles(dir string, names []string, lstat func(string) (os.FileInfo, error)) error {
	for _, rel := range names {
		dst := filepath.Join(dir, rel)
		if _, err := lstat(dst); !os.IsNotExist(err) {
			return fmt.Errorf("cannot create %s, check permissions or an existing file", dst)
		}
	}
	return nil
}
