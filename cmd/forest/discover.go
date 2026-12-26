package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nuulabhq/goforest/mcp"
	"github.com/nuulabhq/goforest/version"
	"github.com/spf13/cobra"
	"golang.org/x/mod/modfile"
	"golang.org/x/mod/semver"
)

// discovery is a small decision aid, not a second source index. Nothing in
// this response is executed. Dependency names are from a fixed allowlist.
type discovery struct {
	Schema   int             `json:"schema"`
	Kind     string          `json:"kind"`
	Root     string          `json:"root"`
	Routers  []string        `json:"routers,omitempty"`
	Declared string          `json:"declared,omitempty"`
	Override bool            `json:"verify_version,omitempty"`
	Guidance string          `json:"guidance"`
	Start    string          `json:"start,omitempty"`
	Preview  string          `json:"preview,omitempty"`
	Plan     *generationPlan `json:"plan,omitempty"`
	Check    string          `json:"check,omitempty"`
}

func newDiscoverCmd() *cobra.Command {
	var asJSON, tenant bool
	var name string
	cmd := &cobra.Command{
		Use: "discover", Short: "Detect the nearest Go project and suggest a safe first step",
		Long:    "Read only local module metadata. For a Forest app, --resource includes an actual dry run. No downloads, code execution or writes.",
		Example: "  forest discover --json\n  forest discover --resource Order --tenant --json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			dir, err := discoveryRoot()
			if err != nil {
				return err
			}
			d, err := discover(dir, name, tenant)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return json.NewEncoder(out).Encode(d)
			}
			fmt.Fprintf(out, "%s (%s)\n", d.Kind, d.Root)
			if len(d.Routers) > 0 {
				fmt.Fprintln(out, "Declared HTTP dependencies:", strings.Join(d.Routers, ", "))
			}
			if d.Declared != "" {
				fmt.Fprintln(out, "Declared Forest version:", d.Declared)
			}
			if d.Override {
				fmt.Fprintln(out, "Verify the active version before using examples. A workspace or replacement can override go.mod.")
			}
			fmt.Fprintln(out, d.Guidance)
			if d.Start != "" {
				fmt.Fprintln(out, d.Start)
			}
			if d.Preview != "" {
				fmt.Fprintln(out, d.Preview)
			}
			if d.Plan != nil {
				d.Plan.print(out)
			}
			if d.Check != "" {
				fmt.Fprintln(out, d.Check)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Return a compact decision and optional generation plan")
	cmd.Flags().StringVar(&name, "resource", "", "Preview this resource against the detected Forest application")
	cmd.Flags().BoolVar(&tenant, "tenant", false, "Preview a tenant resource that denies access until wired")
	return cmd
}

// Only the local CLI walks upwards. An MCP client must never inspect a
// parent project outside the operator's configured workspace.
func discoveryRoot() (string, error) {
	start, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for dir := start; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, "go.mod")); !os.IsNotExist(err) {
			return filepath.Rel(start, dir)
		}
		for _, marker := range []string{".git", "go.work"} {
			if _, err := os.Lstat(filepath.Join(dir, marker)); !os.IsNotExist(err) {
				return ".", nil
			}
		}
		if filepath.Dir(dir) == dir {
			return ".", nil
		}
	}
}

func discover(dir, name string, tenant bool) (discovery, error) {
	d := discovery{Schema: 1, Kind: "new", Root: ".", Start: "forest new shop --starter api --module example.org/shop --verify",
		Guidance: "For a new API, create a separate project. Open shop before previewing an in-memory resource."}
	if !filepath.IsAbs(dir) {
		d.Root = filepath.ToSlash(dir)
	}
	if name != "" && (!validDirectory(name) || !token.IsIdentifier(name)) {
		return d, errors.New("use a simple Go resource name")
	}
	resource := name
	if resource == "" {
		resource = "Order"
	}
	d.Preview = "forest generate resource " + resource
	if tenant {
		d.Preview += " --tenant"
	}
	d.Preview += " --pagination --validation --tests --dry-run"
	root, err := os.OpenRoot(dir)
	if err != nil {
		return d, errors.New("cannot inspect project root")
	}
	defer root.Close()
	if _, err := root.Lstat("go.mod"); os.IsNotExist(err) {
		return d, nil
	}
	data, err := previewSource(root, "go.mod")
	if err != nil {
		return d, errors.New("expected a readable regular go.mod of at most 256 KiB")
	}
	mod, err := modfile.Parse("go.mod", data, nil)
	if err != nil || mod.Module == nil {
		return d, errors.New("check the local go.mod before discovery")
	}
	d.Start, d.Check = "", "go test -race ./..."
	if mod.Module.Mod.Path == frameworkPath {
		d.Kind, d.Preview = "framework", ""
		d.Guidance = "Work on Forest here. For an application use the local checkout in a separate directory."
		d.Start = "forest new ../shop --starter api --forest-dir . --verify"
		return d, nil
	}
	for _, dep := range mod.Require {
		var router string
		switch dep.Mod.Path {
		case frameworkPath:
			d.Declared = dep.Mod.Version
			router = "forest"
		case "github.com/go-chi/chi/v5", "github.com/go-chi/chi":
			router = "chi"
		case "github.com/gin-gonic/gin":
			router = "gin"
		case "github.com/gofiber/fiber/v2", "github.com/gofiber/fiber/v3":
			router = "fiber"
		case "github.com/labstack/echo/v4", "github.com/labstack/echo/v5":
			router = "echo"
		}
		if router != "" && !dep.Indirect {
			d.Routers = append(d.Routers, router)
		}
	}
	slices.Sort(d.Routers)
	d.Routers = slices.Compact(d.Routers)
	if d.Declared == "" {
		d.Kind, d.Preview = "go", ""
		d.Guidance = "Keep the existing router. A Forest app implements http.Handler and can be mounted at a prefix. Add the dependency only if needed."
		d.Start = "go get " + frameworkPath + "@v" + version.Release
		return d, nil
	}
	d.Kind = "forest"
	d.Override = apiWorkspace(dir)
	for _, r := range mod.Replace {
		if r.Old.Path == frameworkPath && (r.Old.Version == "" || r.Old.Version == d.Declared) {
			d.Override = true
		}
	}
	if semver.Compare(d.Declared, "v0.6.0") < 0 && !d.Override {
		d.Guidance = "Use existing handlers. Resource generation requires Forest v0.6.0 or newer."
		d.Preview = ""
		return d, nil
	}
	d.Guidance = "Edit known files directly. For new CRUD, review the in-memory preview from the module root. Run tests only in trusted projects."
	if d.Override {
		d.Guidance += " Verify the workspace or replacement before applying."
	}
	if name != "" {
		plan, err := previewGeneration(dir, "modules", "resource", name, false, resourceOptions{Tenant: tenant, Pagination: true, Validation: true, Tests: true})
		if err != nil {
			return d, err
		}
		d.Plan = &plan
	}
	return d, nil
}

func (c *cliServer) registerDiscovery(srv *mcp.Server) {
	const uri = "forest://discover"
	srv.AddResource(uri, "Forest project and starter guidance", func(_ context.Context, _ *mcp.ExecutionContext) (mcp.ResourceContent, error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		dir, err := c.projectDir(".", "info")
		if err != nil {
			return mcp.ResourceContent{}, err
		}
		d, err := discover(dir, "", false)
		if err != nil {
			return mcp.ResourceContent{}, err
		}
		return mcp.ResourceJSON(uri, d)
	}, mcp.ResourceMIMEType("application/json"))
}
