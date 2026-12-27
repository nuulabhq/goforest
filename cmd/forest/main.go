package main

import (
	"fmt"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/nuulabhq/goforest/mcp/scaffold"
	"github.com/nuulabhq/goforest/version"
)

const lumberjackBanner = `
     .-''''-.        🌲 Forest %s
    /  ____  \       Go application framework
   |  (o)(o)  |  /\  HTTP services · Optional modules · AI tools
   |   (__)   | /  \
   |  /|==|\  |  ||  "Chop through boilerplate."
    \_/#==#\_/   ||
      d    b
`

func main() {
	root := newRootCmd()
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "forest",
		Short: "Forest — Go application framework with AI built in",
		Long:  fmt.Sprintf(lumberjackBanner, version.String()),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}

	root.AddCommand(
		newVersionCmd(), newPluginCmd(), newPackageCmd(),
		newSDKCmd(), newBlueprintPlanCmd(), newBlueprintExportCmd(), newBlueprintBuildCmd("build"), newBlueprintSchemaCmd(),
		newInfoCmd(),
		newDiscoverCmd(),
		newContextCmd(),
		newRecipeCmd(),
		newDoctorCmd(),
		newAPICmd(),
		newBenchmarkCmd(),
		newTracesCmd(),
		newDevCmd(),
		newRoutesCmd(),
		newTestCmd(),
		newProjectCmd(),
		newGenerateCmd(),
		newDeployCmd(),
		newMCPCmd(),
	)
	addProjectCommands(root)
	return root
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print Forest version and build info",
		Run: func(_ *cobra.Command, _ []string) {
			info := version.Get()
			fmt.Printf("Forest %s (release %s, %s)\n", info.Version, info.Release, info.GoVersion)
		},
	}
}

func newGenerateCmd() *cobra.Command {
	var dir string
	var noRegister, dryRun bool
	var options resourceOptions
	cmd := &cobra.Command{
		Use:     "generate <kind> <name>",
		Aliases: []string{"g"},
		Short:   "Generate a feature, application command or other resource",
		Long: `NestJS-style code generators for Forest.

Supported kinds:
  module       Register a feature in main.go and reuse a compatible service if present
  resource     CRUD module with strictly decoded JSON, optional tenant guard and HTTP tests
  command      Application command registered in the starter console
  controller   Typed HTTP controller plus the service if missing
  service      Injectable service provider
  entity       Forest ORM entity + Drizzle-style typed column handles + repository module
  resolver     Forest GraphQL code-first resolver (Query + Mutation)
  microservice Forest Microservice handler (Request-Response RPC + EventPattern)
  guard        Custom forest.Guard
  interceptor  Custom forest.Interceptor
  job          Typed queue job payload & handler
  workflow     Durable workflow definition`,
		Example: "  forest generate resource Order --tenant --pagination --validation --tests --dry-run",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			kind := strings.ToLower(args[0])
			name := args[1]
			if err := options.validate(kind); err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if dryRun {
				plan, err := previewGeneration(".", dir, kind, name, noRegister, options)
				if err != nil {
					return err
				}
				plan.print(out)
				return nil
			}
			if kind == "command" {
				files, err := commandFiles(name, os.ReadFile)
				if err != nil {
					return err
				}
				if err := writeNewFiles(".", files); err != nil {
					return err
				}
				fmt.Fprintf(out, "  CREATE %s\n", commandFilename(name))
				return nil
			}
			plan, err := generateResource(dir, kind, name, options)
			if err != nil {
				return err
			}
			plan.printFiles(out, "")
			if !noRegister && registersModule(kind) {
				pkg := strings.ToLower(sanitizeIdent(name))
				if err := registerModule(dir, pkg); err != nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "  Register %s.Module() manually (%v)\n", pkg, err)
				} else {
					fmt.Fprintln(out, "  REGISTER main.go")
				}
			}
			return nil
		},
	}
	for _, kind := range []string{"api", "sdk", "admin", "tests", "policies", "events", "factories", "seed"} {
		cmd.AddCommand(newBlueprintBuildCmd(kind))
	}
	cmd.Flags().BoolVar(&options.Tenant, "tenant", false, "Resource only. Require verified tenant membership and isolate storage per tenant")
	cmd.Flags().BoolVar(&options.Pagination, "pagination", false, "Resource only. Paginate the list endpoint with page and per_page")
	cmd.Flags().BoolVar(&options.Validation, "validation", false, "Resource only. Require a nonblank name up to 120 characters")
	cmd.Flags().BoolVar(&options.Tests, "tests", false, "Resource only. Add in-process regression tests for the selected features")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview files and registration under this project without writing changes")
	cmd.Flags().BoolVar(&noRegister, "no-register", false, "Generate a feature without editing main.go")
	cmd.Flags().StringVarP(&dir, "dir", "d", "modules", "Target base directory")
	return cmd
}

func newMCPCmd() *cobra.Command {
	mcpCmd := &cobra.Command{
		Use:   "mcp",
		Short: "Connect an AI agent to the Forest CLI or scaffold a tool server",
	}
	var modName string
	newCmd := &cobra.Command{
		Use:   "new <dir>",
		Short: "Scaffold a standalone typed MCP server project",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			target := args[0]
			if modName == "" {
				modName = filepath.Base(target)
			}
			files, err := scaffold.Write(target, scaffold.Options{Name: modName})
			if err != nil {
				return err
			}
			for _, f := range files {
				fmt.Printf("  CREATE %s\n", f)
			}
			return nil
		},
	}
	newCmd.Flags().StringVar(&modName, "name", "", "Project / module name")
	mcpCmd.AddCommand(newCmd, newMCPServeCmd())
	return mcpCmd
}

type resourceFiles struct {
	dir   string
	plan  generationPlan
	files map[string]string
}

func registersModule(kind string) bool {
	return kind == "module" || kind == "mod" || kind == "resource"
}

func generateResource(baseDir, kind, rawName string, options resourceOptions) (generationPlan, error) {
	if kind == "resource" && filepath.IsAbs(baseDir) {
		cwd, err := os.Getwd()
		if err != nil {
			return generationPlan{}, err
		}
		baseDir, err = filepath.Rel(cwd, baseDir)
		if err != nil {
			return generationPlan{}, err
		}
	}
	var project *os.Root
	if filepath.IsLocal(baseDir) {
		root, err := os.OpenRoot(".")
		if err != nil {
			return generationPlan{}, err
		}
		defer root.Close()
		if err := checkGeneratorPaths(root, baseDir, rawName); err != nil {
			return generationPlan{}, err
		}
		project = root
	}
	resource, err := renderResource(baseDir, kind, rawName, project, options)
	if err != nil {
		return generationPlan{}, err
	}
	if err := writeNewFiles(resource.dir, resource.files); err != nil {
		return generationPlan{}, err
	}
	return resource.plan, nil
}

func renderResource(baseDir, kind, rawName string, project *os.Root, options resourceOptions) (*resourceFiles, error) {
	pkg := strings.ToLower(sanitizeIdent(rawName))
	pascal := toPascal(rawName)
	targetDir := filepath.Join(baseDir, pkg)
	if !token.IsIdentifier(pkg) || pkg == "main" || !token.IsIdentifier(pascal) || strings.IndexFunc(rawName, unicode.IsLetter) == -1 {
		return nil, fmt.Errorf("choose a resource name that forms a Go package identifier")
	}
	files := map[string]string{}
	plan := generationPlan{Registration: "none"}
	add := func(kind string, render func(string, string) string) {
		filename := pkg + "_" + kind + ".go"
		plan.Files = append(plan.Files, filepath.Join(targetDir, filename))
		files[filename] = render(pkg, pascal)
	}
	switch kind {
	case "resource":
		return renderCRUD(project, targetDir, pkg, pascal, options)
	case "module", "mod", "controller", "co", "service", "s":
		reuse, err := existingService(project, targetDir, pkg, pascal, kind)
		if err != nil {
			return nil, err
		}
		plan.ReusedService = reuse
		if reuse == "" {
			add("service", serviceTemplate)
		}
		if kind != "service" && kind != "s" {
			add("controller", controllerTemplate)
		}
		if kind == "module" || kind == "mod" {
			add("module", moduleTemplate)
		}
	case "entity", "model":
		add("entity", entityTemplate)
	case "resolver", "gql":
		add("resolver", resolverTemplate)
	case "microservice", "ms", "rpc":
		add("microservice", microserviceTemplate)
	case "guard", "gu":
		add("guard", guardTemplate)
	case "interceptor", "in":
		add("interceptor", interceptorTemplate)
	case "job":
		add("job", jobTemplate)
	case "workflow", "wf":
		add("workflow", workflowTemplate)
	default:
		return nil, fmt.Errorf("unknown generator %q, see forest generate --help", kind)
	}
	return &resourceFiles{dir: targetDir, plan: plan, files: files}, nil
}

func serviceTemplate(pkg, pascal string) string {
	return fmt.Sprintf(`package %s

type %sService struct{}

func New%sService() *%sService {
	return &%sService{}
}

func (s *%sService) FindAll() []string {
	return []string{}
}
`, pkg, pascal, pascal, pascal, pascal, pascal)
}

func controllerTemplate(pkg, pascal string) string {
	return fmt.Sprintf(`package %s

import "github.com/nuulabhq/goforest"

type %sController struct {
	svc *%sService
}

func New%sController(svc *%sService) *%sController {
	return &%sController{svc: svc}
}

func (c *%sController) Prefix() string { return "/%s" }

func (c *%sController) Routes(r *forest.Router) {
	r.GET("/", forest.HandleNoBody(func(_ *forest.Ctx) (map[string]any, error) {
		return map[string]any{"items": c.svc.FindAll()}, nil
	})).Summary("List %s")
}
`, pkg, pascal, pascal, pascal, pascal, pascal, pascal, pascal, pkg, pascal, pkg)
}

func moduleTemplate(pkg, pascal string) string {
	return fmt.Sprintf(`package %s

import "github.com/nuulabhq/goforest"

func Module() *forest.Module {
	return forest.NewModule(%q).
		Providers(forest.Provider(New%sService)).
		Controllers(New%sController)
}
`, pkg, pkg, pascal, pascal)
}

func guardTemplate(pkg, pascal string) string {
	return fmt.Sprintf(`package %s

import "github.com/nuulabhq/goforest"

type %sGuard struct{}

func (g *%sGuard) CanActivate(ctx *forest.Ctx) (bool, error) {
	// Implement authorization check here.
	return true, nil
}
`, pkg, pascal, pascal)
}

func interceptorTemplate(pkg, pascal string) string {
	return fmt.Sprintf(`package %s

import "github.com/nuulabhq/goforest"

type %sInterceptor struct{}

func (i *%sInterceptor) Intercept(ctx *forest.Ctx, next forest.HandlerFunc) error {
	// Before handler
	err := next(ctx)
	// After handler
	return err
}
`, pkg, pascal, pascal)
}

func jobTemplate(pkg, pascal string) string {
	return fmt.Sprintf(`package %s

import (
	"context"

	"github.com/nuulabhq/goforest/queue"
)

const %sJobType = %q

type %sPayload struct {
	ID string `+"`json:\"id\"`"+`
}

func New%sJob(p %sPayload) (*queue.Job, error) {
	return queue.NewJob(%sJobType, p)
}

func Handle%sJob(ctx context.Context, job *queue.Job) error {
	var p %sPayload
	if err := job.UnmarshalPayload(&p); err != nil {
		return err
	}
	return nil
}
`, pkg, pascal, pkg+"_job", pascal, pascal, pascal, pascal, pascal, pascal)
}

func workflowTemplate(pkg, pascal string) string {
	return fmt.Sprintf(`package %s

import (
	"context"

	"github.com/nuulabhq/goforest/workflow"
)

func New%sWorkflow() *workflow.Workflow {
	return workflow.New(%q).
		Step("start", func(ctx context.Context, state *workflow.State) (any, error) {
			state.Set("status", "started")
			return nil, nil
		}).
		Then().
		Build()
}
`, pkg, pascal, pkg)
}

func entityTemplate(pkg, pascal string) string {
	return fmt.Sprintf(`package %s

import (
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/orm"
)

type %s struct {
	orm.SoftDeleteModel
	Name string `+"`orm:\"notNull,index\" validate:\"required,min=2\" json:\"name\"`"+`
}

// %sCols provides Drizzle-style compile-time type-safe column handles.
var %sCols = struct {
	ID        orm.Col[int64]
	Name      orm.Col[string]
	CreatedAt orm.Col[time.Time]
}{
	ID:        orm.Column[int64]("id"),
	Name:      orm.Column[string]("name"),
	CreatedAt: orm.Column[time.Time]("created_at"),
}

// RepositoryModule registers *orm.Repository[%s] in Forest DI.
func RepositoryModule() *forest.Module {
	return forest.NewModule(%q).
		Providers(orm.ForFeature[%s]())
}
`, pkg, pascal, pascal, pascal, pascal, pkg+"_repo", pascal)
}

func resolverTemplate(pkg, pascal string) string {
	return fmt.Sprintf(`package %s

import (
	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/graphql"
)

type %sItem struct {
	ID   string `+"`json:\"id\"`"+`
	Name string `+"`json:\"name\"`"+`
}

type Create%sArgs struct {
	Name string `+"`json:\"name\" validate:\"required,min=2\"`"+`
}

type %sResolver struct{}

func New%sResolver() *%sResolver { return &%sResolver{} }

func (r *%sResolver) Register(s *graphql.Schema) {
	graphql.Query(s, %q, func(_ *forest.Ctx, _ graphql.NoArgs) ([]%sItem, error) {
		return []%sItem{}, nil
	}, graphql.WithDescription("List %s items"))

	graphql.Mutation(s, "create%s", func(_ *forest.Ctx, args Create%sArgs) (%sItem, error) {
		return %sItem{ID: "1", Name: args.Name}, nil
	}, graphql.WithDescription("Create a %s item"))
}
`, pkg, pascal, pascal, pascal, pascal, pascal, pascal, pascal, pkg+"s", pascal, pascal, pkg, pascal, pascal, pascal, pascal, pkg)
}

func microserviceTemplate(pkg, pascal string) string {
	return fmt.Sprintf(`package %s

import (
	"github.com/nuulabhq/goforest/microservice"
)

type %sPingReq struct {
	Message string `+"`json:\"message\" validate:\"required\"`"+`
}

type %sPingRes struct {
	Reply string `+"`json:\"reply\"`"+`
}

type %sHandler struct{}

func New%sHandler() *%sHandler { return &%sHandler{} }

func (h *%sHandler) Register(s *microservice.Server) {
	microservice.Handle(s, "%s.ping", func(_ *microservice.MessageContext, req %sPingReq) (%sPingRes, error) {
		return %sPingRes{Reply: "pong: " + req.Message}, nil
	})

	microservice.OnEvent(s, "%s.*", func(_ *microservice.MessageContext, evt map[string]any) error {
		return nil
	})
}
`, pkg, pascal, pascal, pascal, pascal, pascal, pascal, pascal, pkg, pascal, pascal, pascal, pkg)
}

func sanitizeIdent(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "feature"
	}
	return b.String()
}

func toPascal(s string) string {
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	var b strings.Builder
	for _, p := range parts {
		if len(p) == 0 {
			continue
		}
		runes := []rune(p)
		runes[0] = unicode.ToUpper(runes[0])
		b.WriteString(string(runes))
	}
	if b.Len() == 0 {
		return "Feature"
	}
	return b.String()
}
