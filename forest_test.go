package forest_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest"
	foresttest "github.com/nuulabhq/goforest/testing"
)

type Greeter interface {
	Greet(name string) string
}

type LumberjackGreeter struct {
	prefix string
}

func NewLumberjackGreeter() *LumberjackGreeter {
	return &LumberjackGreeter{prefix: "Timber"}
}

func (g *LumberjackGreeter) Greet(name string) string {
	return g.prefix + ", " + name + "!"
}

type GreetReq struct {
	Name  string `path:"name" validate:"required,min=2"`
	Shout bool   `query:"shout"`
}

type GreetRes struct {
	Message string `json:"message"`
}

type CreateUserReq struct {
	Name  string `json:"name" validate:"required,min=2,max=50"`
	Email string `json:"email" validate:"required,email"`
	Role  string `json:"role" validate:"oneof=admin member"`
}

type UserRes struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Email string `json:"email"`
	Role  string `json:"role"`
}

type UsersController struct {
	greeter Greeter
}

func NewUsersController(g Greeter) *UsersController {
	return &UsersController{greeter: g}
}

func (c *UsersController) Prefix() string { return "/users" }

func (c *UsersController) Routes(r *forest.Router) {
	r.GET("/greet/:name", forest.Handle(func(ctx *forest.Ctx, req GreetReq) (GreetRes, error) {
		msg := c.greeter.Greet(req.Name)
		if req.Shout {
			msg = strings.ToUpper(msg)
		}
		return GreetRes{Message: msg}, nil
	})).Summary("Greet a user")

	r.POST("/", forest.Handle(func(ctx *forest.Ctx, req CreateUserReq) (UserRes, error) {
		return UserRes{
			ID:    "usr_1",
			Name:  req.Name,
			Email: req.Email,
			Role:  req.Role,
		}, nil
	})).Summary("Create a user")
}

func TestAppModulesDIValidationAndOpenAPI(t *testing.T) {
	var initCalled, bootstrapCalled, destroyCalled bool

	usersMod := forest.NewModule("users").
		Providers(
			forest.Provider(NewLumberjackGreeter),
			forest.Bind[Greeter, *LumberjackGreeter](),
		).
		Controllers(NewUsersController).
		OnInit(func(ctx context.Context, c *forest.Container) error {
			initCalled = true
			return nil
		}).
		OnBootstrap(func(ctx context.Context, c *forest.Container) error {
			bootstrapCalled = true
			return nil
		}).
		OnDestroy(func(ctx context.Context, c *forest.Container) error {
			destroyCalled = true
			return nil
		})

	ta := foresttest.New(t, []*forest.Module{usersMod},
		forest.WithName("forest-test"),
		forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{Title: "Forest Test API"}),
	)
	ta.App().Use(forest.RequestID(), forest.SecurityHeaders())
	ta.Start()

	if !initCalled || !bootstrapCalled {
		t.Fatalf("expected lifecycle hooks to run: init=%v bootstrap=%v", initCalled, bootstrapCalled)
	}

	// 1. Typed GET with path + query binding
	var greet GreetRes
	ta.Get("/api/users/greet/gopher").Query("shout", "true").Do().
		ExpectStatus(http.StatusOK).
		ExpectHeader("X-Content-Type-Options", "nosniff").
		DecodeJSON(&greet)
	if greet.Message != "TIMBER, GOPHER!" {
		t.Fatalf("unexpected greet message: %q", greet.Message)
	}

	// 2. Typed POST with validation failure -> 422
	ta.Post("/api/users").JSON(map[string]any{
		"name":  "A",
		"email": "not-an-email",
		"role":  "root",
	}).Do().
		ExpectStatus(http.StatusUnprocessableEntity).
		ExpectBodyContains("validation_error")

	// 3. Typed POST valid -> 201 Created
	var user UserRes
	ta.Post("/api/users").JSON(CreateUserReq{
		Name:  "Paul Bunyan",
		Email: "paul@forest.dev",
		Role:  "admin",
	}).Do().
		ExpectStatus(http.StatusCreated).
		DecodeJSON(&user)
	if user.ID != "usr_1" || user.Email != "paul@forest.dev" {
		t.Fatalf("unexpected user response: %+v", user)
	}

	// 4. OpenAPI 3.1 auto-generated spec & docs UI
	var spec map[string]any
	ta.Get("/openapi.json").Do().ExpectStatus(http.StatusOK).DecodeJSON(&spec)
	if spec["openapi"] != "3.1.0" {
		t.Fatalf("expected OpenAPI 3.1.0, got %v", spec["openapi"])
	}
	paths := spec["paths"].(map[string]any)
	if _, ok := paths["/api/users/greet/{name}"]; !ok {
		t.Fatalf("expected /api/users/greet/{name} in OpenAPI paths, got %v", paths)
	}
	ta.Get("/docs").Do().ExpectStatus(http.StatusOK).ExpectBodyContains("Forest Test API")

	// 5. Health check
	ta.Get("/health").Do().ExpectStatus(http.StatusOK).ExpectBodyContains(`"status":"ok"`)

	// 6. Close runs OnDestroy
	if err := ta.App().Close(context.Background()); err != nil {
		t.Fatalf("close failed: %v", err)
	}
	if !destroyCalled {
		t.Fatalf("expected OnDestroy hook to run")
	}
}

type mockGreeter struct{}

func (mockGreeter) Greet(name string) string { return "Mocked " + name }

func TestPipelineOrderAndProviderOverride(t *testing.T) {
	var order []string

	mod := forest.NewModule("pipe").
		Providers(
			forest.Provider(NewLumberjackGreeter),
			forest.Bind[Greeter, *LumberjackGreeter](),
		).
		Middleware(func(next forest.HandlerFunc) forest.HandlerFunc {
			return func(ctx *forest.Ctx) error {
				order = append(order, "mw:before")
				err := next(ctx)
				order = append(order, "mw:after")
				return err
			}
		}).
		Guards(forest.GuardFunc(func(ctx *forest.Ctx) (bool, error) {
			order = append(order, "guard")
			if ctx.BearerToken() != "secret" {
				return false, forest.Unauthorized("missing token")
			}
			return true, nil
		})).
		Interceptors(forest.InterceptorFunc(func(ctx *forest.Ctx, next forest.HandlerFunc) error {
			order = append(order, "interceptor:before")
			err := next(ctx)
			order = append(order, "interceptor:after")
			return err
		})).
		Controllers(NewUsersController)

	ta := foresttest.New(t, []*forest.Module{mod})
	foresttest.OverrideValue[Greeter](ta, mockGreeter{})

	// Without bearer token -> Guard rejects with 401
	ta.Get("/users/greet/bob").Do().ExpectStatus(http.StatusUnauthorized)

	// With bearer token -> full pipeline runs with overridden mock Greeter
	order = nil
	var res GreetRes
	ta.Get("/users/greet/bob").Bearer("secret").Do().ExpectStatus(http.StatusOK).DecodeJSON(&res)
	if res.Message != "Mocked bob" {
		t.Fatalf("expected overridden greeter, got %q", res.Message)
	}
	want := "mw:before,guard,interceptor:before,interceptor:after,mw:after"
	if got := strings.Join(order, ","); got != want {
		t.Fatalf("pipeline order mismatch: got %q, want %q", got, want)
	}
}

func TestCircularDependencyDetection(t *testing.T) {
	type A struct{}
	type B struct{}
	c := forest.NewContainer()
	c.Register(
		forest.Provider(func(*B) *A { return &A{} }),
		forest.Provider(func(*A) *B { return &B{} }),
	)
	if err := c.ResolveAll(); err == nil || !strings.Contains(err.Error(), "circular dependency") {
		t.Fatalf("expected circular dependency error, got %v", err)
	}
}
