package main

import (
	"cmp"
	"embed"
	"slices"
	"strings"

	"github.com/nuulabhq/goforest/internal/apicatalog"
)

// Embed only reviewed packages covered by the normal Go test suite.
// The app, selected framework and release snapshots never supply these files.
//
//go:embed internal/apiexamples/*/main.go internal/apiexamples/*/main_test.go
var apiExamples embed.FS

type apiImplementation struct {
	Title  string           `json:"title"`
	Source string           `json:"source" jsonschema:"Directory in the CLI source tree, separate from the selected declaration source."`
	Files  []apiExampleFile `json:"files"`
	Setup  string           `json:"setup" jsonschema:"Resolve the example's imports in a separate, trusted module with the selected Forest dependency."`
	Test   string           `json:"test"`
	Run    string           `json:"run"`
}

type apiExampleFile struct {
	Name string `json:"name"`
	Code string `json:"code"`
}

type apiRecipe struct {
	dir     string
	title   string
	primary string
	run     string
	// Match the public declarations used by both files. A symbol can exist in
	// an older tag without the registration options or client used in a test.
	// Keep the checks conservative. Prefer no example to a guessed signature.
	requires map[string]string
}

func guardedHTTPRequirements(routes map[string]string) map[string]string {
	routes["forest.New"] = "func New(rootModules []*Module, opts ...Option) *App"
	routes["forest.App.Router"] = "func (a *App) Router() *Router"
	routes["forest.RouteBuilder.Guards"] = "func (rb *RouteBuilder) Guards(g ...Guard) *RouteBuilder"
	routes["forest.App.Close"] = "func (a *App) Close(ctx context.Context) error"
	routes["forest.App.ServeHTTP"] = "func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request)"
	routes["forest.App.Listen"] = "func (a *App) Listen(addr string) error"
	return routes
}

var apiRecipes = []apiRecipe{
	{
		dir:     "mcp",
		title:   "Typed read-only MCP tool with a stdio server and in-memory client test",
		primary: "mcp.AddTool",
		requires: map[string]string{
			"mcp.AddTool":                 "func AddTool[In, Out any](s *Server, name, description string, fn func(ctx context.Context, in In) (Out, error), opts ...ToolOption)",
			"mcp.NewServer":               "func NewServer(name, version string, opts *ServerOptions) *Server",
			"mcp.ReadOnly":                "func ReadOnly() ToolOption",
			"mcp.OpenWorld":               "func OpenWorld(v bool) ToolOption",
			"mcp.Server.ServeStdio":       "func (s *Server) ServeStdio(ctx context.Context) error",
			"mcp.NewTestClient":           "func NewTestClient(ctx context.Context, srv *Server, opts ...TestClientOption) (*TestClient, error)",
			"mcp.TestClient.ListTools":    "func (tc *TestClient) ListTools(ctx context.Context) ([]*sdk.Tool, error)",
			"mcp.TestClient.CallTool":     "func (tc *TestClient) CallTool(ctx context.Context, name string, args any) (*sdk.CallToolResult, error)",
			"mcp.TestClient.CallToolJSON": "func (tc *TestClient) CallToolJSON(ctx context.Context, name string, args any, dst any) error",
			"mcp.TestClient.Close":        "func (tc *TestClient) Close() error",
		},
	},
	{
		dir:     "http",
		title:   "HTTP module with a service provider, typed controller, OpenAPI and request test",
		primary: "forest.New",
		requires: map[string]string{
			"forest.New":                "func New(rootModules []*Module, opts ...Option) *App",
			"forest.NewModule":          "func NewModule(name string) *Module",
			"forest.Module.Providers":   "func (m *Module) Providers(defs ...ProviderDef) *Module",
			"forest.Module.Controllers": "func (m *Module) Controllers(ctrls ...any) *Module",
			"forest.Provider":           "func Provider(ctor any) ProviderDef",
			"forest.Router.GET":         "func (r *Router) GET(path string, handler any) *RouteBuilder",
			"forest.HandleNoBody":       "func HandleNoBody[Res any](fn func(ctx *Ctx) (Res, error)) RouteHandler",
			"forest.WithGlobalPrefix":   "func WithGlobalPrefix(prefix string) Option",
			"forest.WithOpenAPI":        "func WithOpenAPI(cfg OpenAPIConfig) Option",
			"forest.App.Bootstrap":      "func (a *App) Bootstrap(ctx context.Context) error",
			"forest.App.Close":          "func (a *App) Close(ctx context.Context) error",
			"forest.App.ServeHTTP":      "func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request)",
			"forest.App.Listen":         "func (a *App) Listen(addr string) error",
		},
	},
	{
		dir:     "quotes",
		title:   "HTTP POST with JSON validation, a header guard and request tests",
		primary: "forest.HandleJSON",
		run:     "PRINT_KEY=demo-key go run .",
		requires: guardedHTTPRequirements(map[string]string{
			"forest.Router.POST": "func (r *Router) POST(path string, handler any) *RouteBuilder",
			"forest.HandleJSON":  "func HandleJSON[Req any, Res any](fn func(ctx *Ctx, req Req) (Res, error)) RouteHandler",
			"forest.HeaderGuard": "func HeaderGuard(name string, verify func(string) bool) Guard",
		}),
	},
	{
		dir:     "tenants",
		title:   "Tenant guard and session checks for Forest and net/http with request tests",
		primary: "auth.TenantGuard",
		run:     "STUDIO_TOKEN=demo-token go run .",
		requires: guardedHTTPRequirements(map[string]string{
			"auth.TenantGuard":      "func TenantGuard(param, metaKey string) forest.Guard",
			"forest.TenantSession":  "func TenantSession[T any](r *http.Request, param string, lookup func(string) (T, bool), tenant func(T) string) (T, *HTTPError)",
			"auth.SetPrincipal":     "func SetPrincipal(ctx *forest.Ctx, p *Principal)",
			"auth.PrincipalFromCtx": "func PrincipalFromCtx(ctx *forest.Ctx) (*Principal, bool)",
			"forest.Router.GET":     "func (r *Router) GET(path string, handler any) *RouteBuilder",
			"forest.HandleNoBody":   "func HandleNoBody[Res any](fn func(ctx *Ctx) (Res, error)) RouteHandler",
			"forest.GuardFunc":      "type GuardFunc func(ctx *Ctx) (bool, error)",
			"forest.Ctx.Request":    "func (c *Ctx) Request() *http.Request",
			"forest.Ctx.Param":      "func (c *Ctx) Param(name string) string",
			"forest.Unauthorized":   "func Unauthorized(msg string, args ...any) *HTTPError",
		}),
	},
	{
		dir:     "shelves",
		title:   "Book resource with strict JSON, pagination and in-process HTTP tests",
		primary: "forest.StrictJSON",
		requires: map[string]string{
			"forest.Resource":           "func Resource(r *Router, path string, h ResourceHandlers)",
			"forest.Paginate":           "func Paginate[T any](c *Ctx, items []T) (Page[T], error)",
			"forest.StrictJSON":         "func StrictJSON[Req any, Res any](fn func(*Ctx, Req) (Res, error)) RouteHandler",
			"forest.TrimStringsPipe":    "func TrimStringsPipe() Pipe",
			"forest.RouteBuilder.Pipes": "func (rb *RouteBuilder) Pipes(p ...Pipe) *RouteBuilder",
		},
	},
	{
		dir:     "ai",
		title:   "AI text generation with a local tool and fake model test",
		primary: "ai.GenerateText",
		requires: map[string]string{
			"ai.GenerateText":               "func GenerateText(ctx context.Context, req GenerateTextRequest) (*GenerateTextResult, error)",
			"ai.NewFakeModel":               "func NewFakeModel(steps ...FakeStep) *FakeModel",
			"ai.FakeModel.RespondText":      "func (f *FakeModel) RespondText(text string, usage ...core.Usage) *FakeModel",
			"ai.FakeModel.RespondToolCall":  "func (f *FakeModel) RespondToolCall(id, name string, args any, usage ...core.Usage) *FakeModel",
			"tools.Build":                   "func Build(name string) *ToolBuilder",
			"tools.NewRegistry":             "func NewRegistry() *Registry",
			"tools.ToolBuilder.Description": "func (b *ToolBuilder) Description(desc string) *ToolBuilder",
			"tools.ToolBuilder.Handler":     "func (b *ToolBuilder) Handler(fn func(ctx context.Context, input string) (string, error)) *ToolBuilder",
			"tools.ToolBuilder.Create":      "func (b *ToolBuilder) Create() *Tool",
			"tools.Registry.Register":       "func (r *Registry) Register(tool *Tool) error",
		},
	},
}

// Compare against the operator-selected index. Never infer support from the
// CLI build number, which may match a tag while exposing different APIs.
func (r apiRecipe) supported(edition apiEdition) bool {
	for name, signature := range r.requires {
		key, id, _ := strings.Cut(name, ".")
		index, found := slices.BinarySearchFunc(edition.packages, key, func(p apicatalog.Package, key string) int {
			return strings.Compare(p.Meta.Key, key)
		})
		if !found {
			return false
		}
		symbols := edition.packages[index].Symbols
		i, found := slices.BinarySearchFunc(symbols, id, func(s apicatalog.Symbol, id string) int {
			return strings.Compare(s.ID, id)
		})
		if !found || symbols[i].Code != signature {
			return false
		}
	}
	return true
}

// Explicit example searches can start with a package or task description.
// Never turn a miss on an exact dotted name into a different declaration.
func (edition apiEdition) suggestExample(q string, words []string) string {
	if strings.Contains(q, ".") {
		return ""
	}
	for _, r := range apiRecipes {
		pkg, _, _ := strings.Cut(r.primary, ".")
		title := strings.ToLower(r.title)
		match := true
		for _, word := range words {
			if word != pkg && !strings.Contains(title, word) {
				match = false
				break
			}
		}
		if match && r.supported(edition) {
			return r.primary
		}
	}
	return ""
}

func (edition apiEdition) implementation(symbol string) *apiImplementation {
	for _, r := range apiRecipes {
		if _, ok := r.requires[symbol]; !ok || !r.supported(edition) {
			continue
		}
		dir := "internal/apiexamples/" + r.dir
		ex := &apiImplementation{
			Title: r.title, Source: "cmd/forest/" + dir,
			Setup: "go mod tidy", Test: "go test .", Run: cmp.Or(r.run, "go run ."),
		}
		for _, name := range []string{"main.go", "main_test.go"} {
			code, err := apiExamples.ReadFile(dir + "/" + name)
			if err != nil {
				return nil
			}
			ex.Files = append(ex.Files, apiExampleFile{Name: name, Code: string(code)})
		}
		return ex
	}
	return nil
}
