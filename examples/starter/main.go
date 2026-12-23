package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/events"
	"github.com/nuulabhq/goforest/metrics"
	"github.com/nuulabhq/goforest/queue"
	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/workflow"
)

/* ───────────────────────── Domain & Repository ───────────────────────── */

type Task struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Priority  string    `json:"priority"`
	Done      bool      `json:"done"`
	CreatedAt time.Time `json:"created_at"`
}

type TaskRepo interface {
	Create(title, priority string) Task
	List() []Task
	Get(id string) (Task, bool)
}

type MemoryTaskRepo struct {
	mu    sync.RWMutex
	seq   int
	items map[string]Task
}

func NewMemoryTaskRepo() *MemoryTaskRepo {
	return &MemoryTaskRepo{items: make(map[string]Task)}
}

func (r *MemoryTaskRepo) Create(title, priority string) Task {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	id := fmt.Sprintf("tsk_%d", r.seq)
	t := Task{ID: id, Title: title, Priority: priority, CreatedAt: time.Now().UTC()}
	r.items[id] = t
	return t
}

func (r *MemoryTaskRepo) List() []Task {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Task, 0, len(r.items))
	for _, t := range r.items {
		out = append(out, t)
	}
	return out
}

func (r *MemoryTaskRepo) Get(id string) (Task, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.items[id]
	return t, ok
}

/* ───────────────────────── Service (Constructor DI) ───────────────────────── */

type TasksService struct {
	repo TaskRepo
	bus  *events.Bus
	q    queue.Queue
}

func NewTasksService(repo TaskRepo, bus *events.Bus, q queue.Queue) *TasksService {
	return &TasksService{repo: repo, bus: bus, q: q}
}

func (s *TasksService) Create(ctx context.Context, title, priority string) (Task, error) {
	if priority == "" {
		priority = "normal"
	}
	task := s.repo.Create(title, priority)
	_ = s.bus.Emit(ctx, "task.created", task)
	if job, err := queue.NewJob("task.notify", task); err == nil {
		_ = s.q.Enqueue(ctx, job)
	}
	return task, nil
}

func (s *TasksService) List() []Task { return s.repo.List() }

func (s *TasksService) Get(id string) (Task, error) {
	t, ok := s.repo.Get(id)
	if !ok {
		return Task{}, forest.NotFound("task %q not found", id)
	}
	return t, nil
}

/* ───────────────────────── DTOs & Controller ───────────────────────── */

type CreateTaskDTO struct {
	Title    string `json:"title" validate:"required,min=3,max=120"`
	Priority string `json:"priority" validate:"oneof=low normal high"`
}

type GetTaskDTO struct {
	ID string `path:"id" validate:"required"`
}

type TasksController struct {
	svc   *TasksService
	jwt   *auth.JWT
	cache cache.Store
}

func NewTasksController(svc *TasksService, jwt *auth.JWT, store cache.Store) *TasksController {
	return &TasksController{svc: svc, jwt: jwt, cache: store}
}

func (c *TasksController) Prefix() string { return "/tasks" }

func (c *TasksController) Routes(r *forest.Router) {
	r.GET("/", forest.HandleNoBody(func(_ *forest.Ctx) ([]Task, error) {
		return c.svc.List(), nil
	})).
		Interceptors(cache.Interceptor(c.cache, 10*time.Second)).
		Summary("List all tasks")

	r.GET("/:id", forest.Handle(func(_ *forest.Ctx, req GetTaskDTO) (Task, error) {
		return c.svc.Get(req.ID)
	})).Summary("Get a single task by ID")

	r.POST("/", forest.Handle(func(ctx *forest.Ctx, req CreateTaskDTO) (Task, error) {
		return c.svc.Create(ctx.Context(), req.Title, req.Priority)
	})).
		Guards(auth.JWTGuard(c.jwt), auth.RolesGuard("admin", "member")).
		Summary("Create a task (JWT + RBAC protected)")
}

/* ───────────────────────── Auth Controller ───────────────────────── */

type LoginDTO struct {
	Username string `json:"username" validate:"required,min=2"`
	Role     string `json:"role" validate:"oneof=admin member"`
}

type TokenRes struct {
	Token string `json:"token"`
}

type AuthController struct{ jwt *auth.JWT }

func NewAuthController(jwt *auth.JWT) *AuthController { return &AuthController{jwt: jwt} }
func (c *AuthController) Prefix() string              { return "/auth" }

func (c *AuthController) Routes(r *forest.Router) {
	r.POST("/token", forest.Handle(func(_ *forest.Ctx, req LoginDTO) (TokenRes, error) {
		role := req.Role
		if role == "" {
			role = "member"
		}
		tok, err := c.jwt.Sign(auth.Claims{Subject: req.Username, Roles: []string{role}})
		if err != nil {
			return TokenRes{}, err
		}
		return TokenRes{Token: tok}, nil
	})).Summary("Issue a demo JWT token")
}

/* ───────────────────────── App Assembly ───────────────────────── */

func buildApp() *forest.App {
	tasksModule := forest.NewModule("tasks").
		Providers(
			forest.Provider(NewMemoryTaskRepo),
			forest.Bind[TaskRepo, *MemoryTaskRepo](),
			forest.Provider(NewTasksService),
		).
		Controllers(NewTasksController, NewAuthController)

	app := forest.New([]*forest.Module{
		auth.Module(auth.JWTConfig{
			Secret: "forest-demo-secret-key-change-in-prod",
			Issuer: "forest-starter",
			TTL:    24 * time.Hour,
		}),
		events.Module(),
		cache.Module(nil),
		trace.Module(),
		metrics.Module(nil),
		queue.Module(nil),
		workflow.Module(nil),
		tasksModule,
	},
		forest.WithName("forest-starter"),
		forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "Forest Starter API",
			Description: "NestJS-style modular Go API with Auth, Cache, Events, Queues, Workflows, Tracing & Metrics.",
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
	return app
}

func main() {
	addr := ":8080"
	if p := os.Getenv("PORT"); p != "" {
		addr = ":" + p
	}
	if err := buildApp().Listen(addr); err != nil {
		log.Fatal(err)
	}
}
