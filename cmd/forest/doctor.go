package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/version"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nuulabhq/goforest/config"
	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/plugin/security"
	"github.com/spf13/cobra"
)

type doctorDiagnostic struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Message  string `json:"message"`
	Evidence string `json:"evidence"`
	Fix      string `json:"fix"`
	Check    string `json:"check"`
}

type doctorReport struct {
	SchemaVersion int                `json:"schema_version"`
	Module        string             `json:"module,omitempty"`
	ForestVersion string             `json:"forest_version,omitempty"`
	DocsVersion   string             `json:"docs_version,omitempty"`
	FilesChecked  int                `json:"files_checked"`
	Errors        int                `json:"errors"`
	Warnings      int                `json:"warnings"`
	Truncated     bool               `json:"truncated"`
	OK            bool               `json:"ok"`
	Diagnostics   []doctorDiagnostic `json:"diagnostics"`
}

type doctorOptions struct {
	docsVersion      string
	strict, checkEnv bool
}

func newDoctorCmd() *cobra.Command {
	var opts doctorOptions
	var asJSON bool
	var budget int
	cmd := &cobra.Command{
		Use: "doctor", Short: "Check project dependencies, modules, routes and starter setup",
		Long: "Run at a Go module root. Inspect source without running the app or editing files. Errors return a nonzero status. Warnings fail only in strict mode.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceErrors, cmd.SilenceUsage = true, true
			if err := checkBudget(budget); err != nil {
				return err
			}
			report, err := diagnose(cmd.Context(), ".", opts)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			report.limit(budget)
			if asJSON || budget > 0 {
				if err := json.NewEncoder(out).Encode(report); err != nil {
					return err
				}
			} else {
				fmt.Fprintln(out, "Forest Doctor", report.Module)
				for _, item := range report.Diagnostics {
					fmt.Fprintf(out, "\n%s [%s] %s:%d\n  %s %s\n  Fix   %s\n  Check %s\n", strings.ToUpper(item.Severity), item.Code, item.File, item.Line, item.Message, item.Evidence, item.Fix, item.Check)
				}
				fmt.Fprintf(out, "\n%d Go files checked, %d errors, %d warnings\n", report.FilesChecked, report.Errors, report.Warnings)
				if report.Truncated {
					fmt.Fprintln(out, "Inspection incomplete. Run focused checks in the affected packages.")
				}
			}
			if !report.OK {
				return errors.New("forest doctor found issues")
			}
			return nil
		},
	}
	addBudget(cmd, &budget)
	f := cmd.Flags()
	f.BoolVar(&asJSON, "json", false, "Print a structured report, including when a check fails")
	f.BoolVar(&opts.strict, "strict", false, "Exit with a failure for warnings as well as errors")
	f.StringVar(&opts.docsVersion, "docs-version", "", "Compare against a specific guide version such as v0.5.0 or checkout")
	f.BoolVar(&opts.checkEnv, "check-env", false, "Also check local starter auth and database settings without printing values")
	return cmd
}

// Findings are results, including when OK is false. Only a failed inspection
// itself is an MCP error. The MCP server never reads environment files or checks
// its own credentials on behalf of an agent.
func (c *cliServer) registerDoctor(srv *mcp.Server) {
	type input struct {
		Budget      int    `json:"budget,omitempty"`
		Project     string `json:"project,omitempty" jsonschema:"App directory directly under the workspace or . for the root"`
		DocsVersion string `json:"docs_version,omitempty" jsonschema:"Optional guide version such as v0.5.0 or checkout"`
		Strict      bool   `json:"strict,omitempty" jsonschema:"Set ok to false on warnings as well as errors"`
	}
	mcp.AddTool(srv, "forest_doctor", "Diagnose likely Forest registration, injection, route, dependency and starter problems without running project code. Inspect ok, truncated and diagnostics before editing.", func(ctx context.Context, in input) (doctorReport, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		dir, err := c.projectDir(in.Project, "info")
		if err != nil {
			return doctorReport{}, err
		}
		if err := checkBudget(in.Budget); err != nil {
			return doctorReport{}, err
		}
		report, err := diagnose(ctx, dir, doctorOptions{strict: in.Strict, docsVersion: in.DocsVersion})
		report.limit(in.Budget)
		return report, err
	}, mcp.ReadOnly(), mcp.OpenWorld(false))
}

func (r *doctorReport) add(level, code, file string, line int, msg, evidence, fix, check string) {
	if level == "error" {
		r.Errors++
	} else {
		r.Warnings++
	}
	if len(r.Diagnostics) >= 100 {
		r.Truncated = true
		return
	}
	r.Diagnostics = append(r.Diagnostics, doctorDiagnostic{code, level, file, max(line, 1), msg, evidence, fix, check})
}

func diagnose(ctx context.Context, dir string, opts doctorOptions) (doctorReport, error) {
	r := doctorReport{SchemaVersion: 1, DocsVersion: opts.docsVersion, Diagnostics: []doctorDiagnostic{}}
	if v := opts.docsVersion; v != "" && v != "checkout" && !validAPIVersion(v) {
		return r, errors.New("use a Forest version such as v0.5.0 or checkout")
	}
	if err := ctx.Err(); err != nil {
		return r, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return r, errors.New("cannot inspect project directory")
	}
	defer root.Close()
	if !regularPath(root, "go.mod") {
		r.add("error", "module.manifest", "go.mod", 1, "Cannot inspect the Go module.", "No regular go.mod was found.", "Change to the application root or restore go.mod.", "forest context --json")
		return r, nil
	}
	p, err := inspectProject(dir)
	if err != nil {
		r.add("error", "module.invalid", "go.mod", 1, "Cannot read the module declaration.", "Expected one supported module path and a manifest up to 256 KiB.", "Inspect the module directive and file permissions.", "forest context --json")
		return r, nil
	}
	r.Module, r.ForestVersion = p.Module, p.ForestVersion
	r.Truncated = p.Truncated
	scan := newDoctorScan(root, &r, p)
	if err := scan.read(ctx); err != nil {
		return r, err
	}
	r.checkModule(root, p, scan.usesForest)
	r.checkSetup(root, p, opts.checkEnv)
	for _, file := range []string{"forest.plugin.json", pluginLockFile, pluginBase} {
		if _, err := root.Lstat(file); err == nil {
			if report, err := pluginCheckProject(dir); err != nil {
				r.add("error", "plugin.contract", file, 1, "Plugin inspection failed.", err.Error(), "Review generated files or restore the locked release.", "forest plugin doctor")
			} else {
				for id, scan := range report.Security {
					if scan.Status != security.Review {
						continue
					}
					check := "forest plugin scan --installed"
					if id == "." {
						check = "forest plugin scan"
					}
					r.add("warning", "plugin.review", file, 1, "Plugin source needs review.", id+": "+scan.Findings[0].Message, "Review the full scan and confirm the permissions and source digest.", check)
				}
			}
			break
		}
	}
	if r.Truncated {
		r.add("warning", "scan.incomplete", "go.mod", 1, "Source inspection reached a limit.", "Some files or findings were omitted.", "Review large files and generated packages separately.", "go test ./...")
	}
	if !r.Truncated && p.Kind != "framework" {
		scan.analyze()
	}
	slices.SortStableFunc(r.Diagnostics, func(a, b doctorDiagnostic) int {
		return cmp.Or(cmp.Compare(a.Severity, b.Severity), cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.Code, b.Code), cmp.Compare(a.Evidence, b.Evidence))
	})
	r.OK = r.Errors == 0 && (!opts.strict || r.Warnings == 0)
	return r, ctx.Err()
}

func (r *doctorReport) checkModule(root *os.Root, p projectContext, usesForest bool) {
	mod := string(p.source(root, "go.mod"))
	lineOf := func(key string) int {
		for i, s := range strings.Split(mod, "\n") {
			text, _, _ := strings.Cut(s, "//")
			if strings.Contains(text, key) {
				return i + 1
			}
		}
		return 1
	}
	if p.Kind != "framework" && !usesForest && p.ForestVersion == "" {
		r.add("warning", "forest.undetected", "go.mod", 1, "No Forest application was detected.", "The scanned packages do not import Forest.", "Check the working directory and application entry point.", "forest context --json")
		return
	}
	if version.Compare("go"+p.GoVersion, "go1.26") < 0 {
		r.add("error", "go.version", "go.mod", lineOf("go "), "This Forest checkout needs Go 1.26 or newer.", "The go directive is missing, invalid or older.", "Use a compatible Go toolchain and update the go directive.", "go version")
	}
	line := lineOf(frameworkPath)
	if p.Kind != "framework" && p.ForestVersion == "" {
		r.add("error", "forest.requirement", "go.mod", line, "Forest is imported without a recognized requirement.", "No supported Forest version was found in go.mod.", "Add the intended Forest dependency, then review the module diff.", "go mod tidy")
	}
	if !regularPath(root, "go.sum") && !regularPath(root, "vendor/modules.txt") {
		r.add("warning", "dependencies.unresolved", "go.mod", line, "Dependency checksums are absent.", "No go.sum or vendored module index was found.", "Resolve dependencies before the first build.", "go mod tidy")
	}
	requested := r.DocsVersion
	actual := p.ForestVersion
	if p.Kind == "framework" {
		actual = "checkout"
	}
	if p.ForestReplaced || apiWorkspace(root.Name()) {
		r.add("warning", "forest.override", "go.mod", line, "The required version may differ from the build.", "A Forest replacement or local workspace is present.", "Check the effective source before using release documentation.", "go list -m "+frameworkPath)
	} else if requested != "" && actual != "" && requested != actual {
		r.add("warning", "docs.version", "go.mod", line, "The selected guide and project differ.", "Guide "+requested+", project "+actual+".", "Check the symbol against the declared dependency before using it.", "forest api forest.New --json")
	}
}

func (r *doctorReport) checkSetup(root *os.Root, p projectContext, checkEnv bool) {
	has := func(feature string) bool { return slices.Contains(p.Features, feature) }
	if (has("vue") || has("react") || has("noxid")) && regularPath(root, "website.go") {
		entry := "web/assets/app.js"
		fix := "Install frontend dependencies and build before compiling Go."
		if has("noxid") {
			entry = "web/assets/dist/index.html"
			fix = "Use a Noxid compiler with FOREST support on PATH or set NOXID_BIN or NOXID_DIR to an absolute path. " + fix
		}
		if !regularPath(root, entry) {
			r.add("warning", "frontend.bundle", "website.go", 1, "The frontend bundle is missing.", "The generated website expects "+entry+".", fix, frontendBuildCommand)
		}
	}
	if !checkEnv {
		return
	}
	if (has("postgres") || has("mysql")) && regularPath(root, "database.go") && os.Getenv("DATABASE_URL") == "" {
		r.add("error", "config.database", "database.go", 1, "The database connection is unset.", "The generated database loader reads DATABASE_URL from the process.", "Export the development database connection through the app environment.", "forest doctor --check-env")
	}
	if !(has("jwt") || has("api-key")) || !regularPath(root, "auth.go") {
		return
	}
	// Check only the starter's fixed names. No values, parsing errors or
	// custom paths from the app are included in the result.
	if info, err := root.Lstat(".env"); !os.IsNotExist(err) && (err != nil || !info.Mode().IsRegular() || info.Size() > contextSourceLimit) {
		r.add("error", "config.env", "auth.go", 1, "Cannot check starter credentials.", "The .env file is not an ordinary small file.", "Check .env locally or use the process environment.", "forest doctor --check-env")
		return
	}
	type settings struct {
		Login    string `env:"LOGIN_USER"`
		Password string `env:"LOGIN_PASSWORD"`
		Secret   string `env:"JWT_SECRET"`
		Key      string `env:"API_KEY"`
	}
	vars, err := config.Load[settings](config.Options{EnvFiles: []string{filepath.Join(root.Name(), ".env")}})
	if err != nil || has("jwt") && (vars.Login == "" || len(vars.Password) < 16 || len(vars.Secret) < 32) || has("api-key") && len(vars.Key) < 32 {
		need := "API_KEY needs at least 32 bytes."
		if has("jwt") {
			need = "Set LOGIN_USER, LOGIN_PASSWORD (16+ bytes) and JWT_SECRET (32+ bytes)."
		}
		r.add("error", "config.auth", "auth.go", 1, "Starter credentials are missing or invalid.", need, "Use private local environment settings.", "forest doctor --check-env")
	}
}
