package main

import (
	"fmt"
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
    /  ____  \       Modular Pure-Go Framework
   |  (o)(o)  |  /\  NestJS Architecture · Fastify Speed · AI Ready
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
		Short: "Forest — modular pure-Go application & AI framework",
		Long:  fmt.Sprintf(lumberjackBanner, version.String()),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cmd.Help()
		},
	}

	root.AddCommand(
		newVersionCmd(),
		newInfoCmd(),
		newDevCmd(),
		newRoutesCmd(),
		newTestCmd(),
		newProjectCmd(),
		newGenerateCmd(),
		newMCPCmd(),
	)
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

func newProjectCmd() *cobra.Command {
	var modulePath string
	cmd := &cobra.Command{
		Use:   "new <name>",
		Short: "Scaffold a new modular Forest application",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			name := args[0]
			if modulePath == "" {
				modulePath = name
			}
			if err := scaffoldApp(name, modulePath); err != nil {
				return err
			}
			fmt.Printf("🌲 Created Forest application %q\n\n", name)
			fmt.Printf("Next steps:\n  cd %s\n  go mod tidy\n  go run .\n\n", name)
			fmt.Println("Docs UI:  http://localhost:8080/docs")
			fmt.Println("OpenAPI:  http://localhost:8080/openapi.json")
			fmt.Println("Health:   http://localhost:8080/health")
			return nil
		},
	}
	cmd.Flags().StringVar(&modulePath, "module", "", "Go module path (defaults to app name)")
	return cmd
}

func newGenerateCmd() *cobra.Command {
	var dir string
	cmd := &cobra.Command{
		Use:     "generate <kind> <name>",
		Aliases: []string{"g"},
		Short:   "Generate a module, controller, service, entity, resolver, guard, interceptor, job, or workflow",
		Long: `NestJS-style code generators for Forest.

Supported kinds:
  module       Full feature module (module + controller + service)
  controller   Typed HTTP controller
  service      Injectable service provider
  entity       Forest ORM entity + Drizzle-style typed column handles + repository module
  resolver     Forest GraphQL code-first resolver (Query + Mutation)
  microservice Forest Microservice handler (Request-Response RPC + EventPattern)
  guard        Custom forest.Guard
  interceptor  Custom forest.Interceptor
  job          Typed queue job payload & handler
  workflow     Durable workflow definition`,
		Args: cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			kind := strings.ToLower(args[0])
			name := args[1]
			files, err := generateResource(dir, kind, name)
			if err != nil {
				return err
			}
			for _, f := range files {
				fmt.Printf("  CREATE %s\n", f)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&dir, "dir", "d", "modules", "Target base directory")
	return cmd
}

func newMCPCmd() *cobra.Command {
	mcpCmd := &cobra.Command{
		Use:   "mcp",
		Short: "MCP server scaffolding utilities",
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
	mcpCmd.AddCommand(newCmd)
	return mcpCmd
}

func scaffoldApp(dir, modulePath string) error {
	files := map[string]string{
		"go.mod": fmt.Sprintf(`module %s

go 1.26.0

require github.com/nuulabhq/goforest v0.1.0
`, modulePath),
		".env.example": `PORT=8080
APP_ENV=development
JWT_SECRET=change-me-to-a-long-random-secret
`,
		"main.go": fmt.Sprintf(`package main

import (
	"log"
	"os"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/events"
	"github.com/nuulabhq/goforest/metrics"
	"github.com/nuulabhq/goforest/queue"
	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/workflow"

	"%s/modules/greeting"
)

func main() {
	app := forest.New([]*forest.Module{
		events.Module(),
		cache.Module(nil),
		trace.Module(),
		metrics.Module(nil),
		queue.Module(nil),
		workflow.Module(nil),
		greeting.Module(),
	},
		forest.WithName(%q),
		forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       %q + " API",
			Description: "Built with Forest — the modular pure-Go framework.",
		}),
	)

	app.Use(
		forest.Recover(app.Logger()),
		forest.RequestID(),
		forest.SecurityHeaders(),
		forest.CORS(forest.DefaultCORSConfig()),
		forest.Logger(app.Logger()),
	)
	app.UseInterceptors(trace.Interceptor())

	addr := ":8080"
	if p := os.Getenv("PORT"); p != "" {
		addr = ":" + p
	}
	if err := app.Listen(addr); err != nil {
		log.Fatal(err)
	}
}
`, modulePath, filepath.Base(dir), toPascal(filepath.Base(dir))),
		"modules/greeting/greeting.go": `package greeting

import (
	"github.com/nuulabhq/goforest"
)

type GreetReq struct {
	Name string ` + "`path:\"name\" validate:\"required,min=2\"`" + `
}

type GreetRes struct {
	Message string ` + "`json:\"message\"`" + `
}

type Service struct{}

func NewService() *Service { return &Service{} }

func (s *Service) Hello(name string) string {
	return "Timber, " + name + "! Welcome to Forest."
}

type Controller struct {
	svc *Service
}

func NewController(svc *Service) *Controller { return &Controller{svc: svc} }

func (c *Controller) Prefix() string { return "/greetings" }

func (c *Controller) Routes(r *forest.Router) {
	r.GET("/:name", forest.Handle(func(_ *forest.Ctx, req GreetReq) (GreetRes, error) {
		return GreetRes{Message: c.svc.Hello(req.Name)}, nil
	})).Summary("Say hello from Forest")
}

func Module() *forest.Module {
	return forest.NewModule("greeting").
		Providers(forest.Provider(NewService)).
		Controllers(NewController)
}
`,
	}

	for rel, content := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func generateResource(baseDir, kind, rawName string) ([]string, error) {
	pkg := strings.ToLower(sanitizeIdent(rawName))
	pascal := toPascal(rawName)
	targetDir := filepath.Join(baseDir, pkg)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return nil, err
	}

	write := func(filename, content string) (string, error) {
		p := filepath.Join(targetDir, filename)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			return "", err
		}
		return p, nil
	}

	var created []string
	switch kind {
	case "module", "mod":
		f1, err := write(pkg+"_service.go", serviceTemplate(pkg, pascal))
		if err != nil {
			return nil, err
		}
		f2, err := write(pkg+"_controller.go", controllerTemplate(pkg, pascal))
		if err != nil {
			return nil, err
		}
		f3, err := write(pkg+"_module.go", moduleTemplate(pkg, pascal))
		if err != nil {
			return nil, err
		}
		created = append(created, f1, f2, f3)
	case "controller", "co":
		f, err := write(pkg+"_controller.go", controllerTemplate(pkg, pascal))
		if err != nil {
			return nil, err
		}
		created = append(created, f)
	case "service", "s":
		f, err := write(pkg+"_service.go", serviceTemplate(pkg, pascal))
		if err != nil {
			return nil, err
		}
		created = append(created, f)
	case "guard", "gu":
		f, err := write(pkg+"_guard.go", guardTemplate(pkg, pascal))
		if err != nil {
			return nil, err
		}
		created = append(created, f)
	case "interceptor", "in":
		f, err := write(pkg+"_interceptor.go", interceptorTemplate(pkg, pascal))
		if err != nil {
			return nil, err
		}
		created = append(created, f)
	case "job":
		f, err := write(pkg+"_job.go", jobTemplate(pkg, pascal))
		if err != nil {
			return nil, err
		}
		created = append(created, f)
	case "workflow", "wf":
		f, err := write(pkg+"_workflow.go", workflowTemplate(pkg, pascal))
		if err != nil {
			return nil, err
		}
		created = append(created, f)
	case "entity", "model":
		f, err := write(pkg+"_entity.go", entityTemplate(pkg, pascal))
		if err != nil {
			return nil, err
		}
		created = append(created, f)
	case "resolver", "gql":
		f, err := write(pkg+"_resolver.go", resolverTemplate(pkg, pascal))
		if err != nil {
			return nil, err
		}
		created = append(created, f)
	case "microservice", "ms", "rpc":
		f, err := write(pkg+"_microservice.go", microserviceTemplate(pkg, pascal))
		if err != nil {
			return nil, err
		}
		created = append(created, f)
	default:
		return nil, fmt.Errorf("unknown generator kind %q (expected module, controller, service, entity, resolver, microservice, guard, interceptor, job, workflow)", kind)
	}
	return created, nil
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
		Step("start", func(ctx context.Context, state *workflow.State) error {
			state.Set("status", "started")
			return nil
		}).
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
