# HTTP, Controllers & Versioning

Register an endpoint on an existing Forest router, bind inputs from the URL and JSON body, and return a typed response. Add a controller when several operations share dependencies or a URL prefix.

[Build a small resource with strict JSON and pagination](/docs/http-controllers/resource-handlers) or [generate tenant-scoped CRUD](/docs/cli-deployment/resource-generation) with Forest v0.6.0 or later.

[Choose an HTTP engine](/docs/http-controllers/http-engines) to compare the default Go server with the optional buffered HTTP/1.1 listener for small APIs.

To use an API from a user interface, [start with a frontend example](/docs/http-controllers/frontends), [explore more web frameworks](/docs/http-controllers/web-clients) or [make a mobile or desktop request](/docs/http-controllers/mobile-desktop).

For example, a trail editor accepts a replacement title and returns the stored record. Define the writable fields independently from the response. The path identifies the trail and the JSON contains only the title.

```go
package example

import (
	"context"

	"github.com/nuulabhq/goforest"
)

type Rename struct {
	ID    string `path:"id" json:"-" validate:"required"`
	Title string `json:"title" validate:"required,min=2,max=100"`
}
type Trail struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

func Mount(r *forest.Router, save func(context.Context, string, string) (Trail, error)) {
	r.PUT("/trails/:id", forest.Handle(func(c *forest.Ctx, in Rename) (Trail, error) {
		return save(c.Context(), in.ID, in.Title)
	})).Summary("Rename a trail").Pipes(forest.TrimStringsPipe()).
		Response(422, "Invalid title")
}
```

Call `Mount(app.Router(), service.Rename)` before serving. `PUT /trails/cedar` with `{"title":"  Cedar Loop  "}` passes `cedar` and `Cedar Loop` to the service. A malformed body produces `400`, an empty title produces `422` and a successful save returns `200`. If your endpoint also calls another service, use the [outbound HTTP client](/docs/http-controllers/http-client) with a deadline derived from `c.Context()`.

## Controllers & Routing

[Build and exercise a router](/docs/http-controllers/routing) with a controller prefix.

A controller implements `forest.Controller` by registering routes in `Routes`. An optional `Prefix` method scopes the URLs. In the following fragment, `ArticlesService` supplies your domain operations, and the named `jwt` strategy comes from [Passport](/docs/security-auth/passport). Wire the controller with `module.Controllers(NewArticlesController)`.

```go
type ArticlesController struct {
	svc *ArticlesService
}

func NewArticlesController(svc *ArticlesService) *ArticlesController {
	return &ArticlesController{svc: svc}
}

// Optional PrefixedController interface mounts all routes under /articles.
func (c *ArticlesController) Prefix() string { return "/articles" }

func (c *ArticlesController) Routes(r *forest.Router) {
	r.Tags("Articles") // default OpenAPI tag for all routes here

	r.GET("", forest.Handle(c.List)).Summary("List articles")
	r.GET("/:id", forest.Handle(c.Get)).Summary("Get article by ID")
	r.POST("", forest.Handle(c.Create)).Guards(auth.AuthGuard("jwt")).Summary("Create article")
	r.DELETE("/:id", forest.HandleVoid(c.Delete)).Guards(auth.AuthGuard("jwt")).Summary("Delete article")

	// Sub-groups inherit prefix, middleware, guards, interceptors, pipes, filters, versions, and tags.
	admin := r.Group("/admin").Guards(auth.AuthGuard("jwt"), auth.RolesGuard("admin"))
	admin.POST("/reindex", forest.HandleNoBody(c.Reindex))
}
```

For quick routes without defining a controller struct, use `forest.ControllerFunc`:

```go
statusMod := forest.NewModule("status").
	Controllers(forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/status", func(ctx *forest.Ctx) error {
			return ctx.OK(map[string]string{"status": "operational"})
		})
	}))
```

### Supported Route Patterns & Handlers

- **Path parameters**: `:id` or `{id}` (e.g. `/users/:id/posts/{postId}`)
- **Wildcards**: `*filepath` (e.g. `/assets/*filepath`)
- **Precedence**: Static segments > parameter segments > wildcard segments; `HEAD` falls back to `GET` automatically.
- **Handler types accepted by `r.GET/POST/PUT/PATCH/DELETE/OPTIONS/HEAD/Add`**:
  - Typed handlers: `forest.Handle[Req, Res]`, `forest.HandleNoBody[Res]`, `forest.HandleVoid[Req]`
  - Forest handlers: `forest.HandlerFunc` / `func(*forest.Ctx) error`
  - Standard Go handlers: `http.Handler` and `http.HandlerFunc`

---

## Typed Handlers, Binding & Validation

[Test binding and validation](/docs/http-controllers/validation) with valid and invalid requests.

Choose the helper based on the body a caller sends and the response you want to produce. A handler that explicitly writes a response takes responsibility for the status and body.

| Helper | Signature | Default Success Status |
| --- | --- | --- |
| `forest.Handle[Req, Res]` | `func(ctx *forest.Ctx, req Req) (Res, error)` | `201 Created` for `POST`, `200 OK` otherwise |
| `forest.HandleNoBody[Res]` | `func(ctx *forest.Ctx) (Res, error)` | `200 OK` |
| `forest.HandleVoid[Req]` | `func(ctx *forest.Ctx, req Req) error` | `204 No Content` |

### Struct-Tag Binding

A single `Req` struct can bind fields from **path params, query params (with `default`), HTTP headers, and JSON request bodies** simultaneously:

```go
type UpdateTaskReq struct {
	ID       int64    `path:"id" json:"-" validate:"required,gt=0"`
	Locale   string   `header:"Accept-Language" json:"-"`
	DryRun   bool     `query:"dry_run" json:"-" default:"false"`
	Tags     []string `query:"tags" json:"-"` // comma-separated, e.g. ?tags=go,api
	Title    string   `json:"title" validate:"required,min=3,max=120"`
	Priority string   `json:"priority" validate:"required,oneof=low medium high"`
	Slug     string   `json:"slug" validate:"required,pattern=^[a-z0-9-]+$"`
	Email    string   `json:"assignee_email" validate:"omitempty,email"`
}

// Optional custom cross-field validation via forest.Validatable:
func (r UpdateTaskReq) Validate() error {
	if r.Priority == "high" && r.Email == "" {
		return forest.ValidationErrors{{
			Field:   "assignee_email",
			Rule:    "custom",
			Message: "high priority tasks must have an assignee_email",
		}}
	}
	return nil
}
```

### Supported `validate` Rules & `TrimStringsPipe`

| Rule | Applies To | Example |
| --- | --- | --- |
| `required` | Any non-zero value (whitespace-only strings count as empty) | `validate:"required"` |
| `omitempty` | Documents an optional field. Forest already skips zero values unless `required` is set. | `validate:"omitempty,url"` |
| `min=N`, `max=N` | String rune length, slice/map length, or numeric value | `validate:"min=2,max=64"` |
| `gt=N`, `gte=N`, `lt=N`, `lte=N` | Numeric comparisons | `validate:"gte=1,lte=100"` |
| `oneof=a b c` | Space-separated allowed values | `validate:"oneof=draft published"` |
| `email`, `url`, `uuid`, `alpha`, `alphanum` | Built-in format checks | `validate:"required,uuid"` |
| `pattern=REGEX` | Regular expression match on strings | `validate:"pattern=^[A-Z]{2}[0-9]{4}$"` |

Attach `forest.TrimStringsPipe()` globally (or per module/route) to automatically trim whitespace from all exported string fields on bound DTOs **before** validation runs:

```go
app.UsePipes(forest.TrimStringsPipe())
```

---

## API Versioning

[Route multiple API versions](/docs/http-controllers/versioning) in one application.

Enable API versioning with `forest.WithVersioning(forest.VersioningConfig{...})`. Forest supports all four NestJS-style strategies:

| Mode (`VersioningType`) | How Version Is Resolved | Default Option |
| --- | --- | --- |
| `forest.VersionURI` | URL segment (e.g. `/api/v1/users`) | `Prefix: "v"` |
| `forest.VersionHeader` | HTTP request header | `Header: "X-API-Version"` |
| `forest.VersionMediaType` | `Accept` header parameter (e.g. `application/json; v=2`) | `MediaTypeKey: "v="` |
| `forest.VersionCustom` | Custom `Extractor: func(r *http.Request) string` | — |

### Global Prefix Ordering, Multi-Version & `VersionNeutral`

When combining `WithGlobalPrefix("/api")` and `VersionURI`, Forest places the version segment **after the global prefix**: `/api/v1/users`, `/api/v2/users`.

```go
app := forest.New([]*forest.Module{usersMod},
	forest.WithGlobalPrefix("/api"),
	forest.WithVersioning(forest.VersioningConfig{
		Type:           forest.VersionURI,
		Prefix:         "v",
		DefaultVersion: "1",
	}),
)

func (c *UsersController) Routes(r *forest.Router) {
	// Single route served on both /api/v1/users and /api/v2/users:
	r.GET("", forest.HandleNoBody(c.List)).Versions("1", "2")

	// Router-level version group:
	v2 := r.Group("").Version("2")
	v2.GET("/:id", forest.Handle(c.GetV2))

	// Accessible regardless of version (no /vN prefix added):
	r.GET("/status", c.Status).Version(forest.VersionNeutral)
}
```

---

## Signed & Expiring URLs

Sign the final path and query of a download link and verify it on the receiving route. A signature covers those fields. Check authorization and one-time use separately when required.

```go
// Generate a URL valid for 15 minutes (signs path + canonical sorted query string):
signed, err := forest.TemporarySignedURL("/api/downloads/invoice-42?format=pdf", urlSecret, 15*time.Minute)

// Permanent signed URL (no expiration):
perm, err := forest.SignedURL("/api/unsubscribe?user=42", urlSecret)

// Protect the route with SignedURLGuard (supports multiple secrets for key rotation):
r.GET("/downloads/:id", c.DownloadInvoice).
	Guards(forest.SignedURLGuard(currentSecret, previousSecret))
```

You can also verify manually anywhere via `forest.VerifySignedURL(rawURL, secrets...)`.

---

## Signed Cookies

A signed cookie allows the reader to verify integrity. Its value remains visible to clients. During rotation, write with the current key and supply both accepted keys when reading.

```go
// Issue an HMAC-signed cookie:
ctx.SetSignedCookie(&http.Cookie{
	Name:     "prefs",
	Value:    "theme=dark",
	Path:     "/",
	HttpOnly: true,
	Secure:   true,
	SameSite: http.SameSiteLaxMode,
}, currentSecret)

// Read & verify against current and rotated secrets:
val, err := ctx.SignedCookie("prefs", currentSecret, previousSecret)

// Expire a cookie on the client:
ctx.ClearCookie("prefs")
```

---

## Response Compression (Gzip & Deflate)

`forest.Compress` negotiates `gzip` or `deflate` via `Accept-Encoding` (including `q=` weights), automatically bypassing WebSockets, SSE (`text/event-stream`), NDJSON, `204`/`304`, already-encoded responses, and bodies smaller than `MinSize`:

```go
app.Use(forest.Compress(forest.CompressConfig{
	Level:   gzip.DefaultCompression,
	MinSize: 1024, // skip responses < 1 KB
	Filter: func(ctx *forest.Ctx) bool {
		return !strings.HasPrefix(ctx.Path(), "/api/exports/raw")
	},
}))
```

---

## File Uploads

[Test a multipart upload](/docs/http-controllers/uploads) and its rejection path.

Forest validates multipart uploads directly on `*forest.Ctx` with size limits, file-count limits, extension allow-lists, and optional magic-byte MIME sniffing (`SniffMIME: true` uses `http.DetectContentType` instead of trusting client headers).

```go
// Choose one reader for the request. This first form accepts one avatar.
file, err := ctx.File("avatar", forest.FileUploadConfig{
	MaxSize:     5 << 20,
	MaxCount:    1,
	AllowedMIME: []string{"image/png", "image/jpeg", "image/webp"},
	AllowedExts: []string{".png", ".jpg", ".jpeg", ".webp"},
	SniffMIME:   true,
})
if err != nil {
	return err // returns 400 or 422 automatically
}
savedPath, err := file.SaveTo(avatarDirectory) // a new directory for this upload
if err != nil { return err }

// 2. Multiple files from one field
docs, err := ctx.Files("attachments", forest.FileUploadConfig{MaxCount: 5, MaxSize: 10 << 20})

// 3. Multiple named fields with independent rules
fields, err := ctx.FileFields(
	forest.FileFieldSpec{Name: "cover", MaxCount: 1, Required: true, Config: forest.FileUploadConfig{AllowedMIME: []string{"image/*"}, SniffMIME: true}},
	forest.FileFieldSpec{Name: "gallery", MaxCount: 10},
)

// 4. Any multipart field name
allFiles, err := ctx.AnyFiles(forest.FileUploadConfig{MaxCount: 10})

// 5. Stream parts directly. Enforce the expected name and size in the callback.
err = ctx.StreamFiles(func(part *forest.StreamedPart) error {
	_, err := io.Copy(dstWriter, part.Reader)
	return err
})
```

---

## Streaming, Downloads & Static Assets

```go
// StreamableFile: streams any io.Reader (auto-closed if io.Closer) with headers & disposition
r.GET("/reports/:id", func(ctx *forest.Ctx) error {
	rc, size, err := reportSvc.OpenCSV(ctx.Context(), ctx.Param("id"))
	if err != nil {
		return err
	}
	sf := forest.NewStreamableFile(rc,
		forest.WithStreamType("text/csv; charset=utf-8"),
		forest.WithStreamFilename("monthly-report.csv"),
		forest.WithStreamLength(size),
	)
	return ctx.SendStream(sf)
})

// StreamNDJSON: flush-per-object newline-delimited JSON with client-disconnect detection
r.GET("/events/export", func(ctx *forest.Ctx) error {
	return ctx.StreamNDJSON(func(emit func(any) error) error {
		for _, row := range rows {
			if err := emit(row); err != nil {
				return err
			}
		}
		return nil
	})
})

// StreamChunks: flush-per-chunk arbitrary byte stream (e.g. LLM token streams)
r.GET("/stream", func(ctx *forest.Ctx) error {
	return ctx.StreamChunks("text/plain; charset=utf-8", func(write func([]byte) error) error {
		return write([]byte("chunk-1\n"))
	})
})

// Disk files, attachment downloads, and static fs.FS (os.DirFS or embed.FS)
r.GET("/preview", func(ctx *forest.Ctx) error { return ctx.SendFile("./public/guide.pdf") })
r.GET("/download", func(ctx *forest.Ctx) error { return ctx.Download("./public/guide.pdf", "Forest-Guide.pdf") })
r.GET("/assets/*filepath", forest.Static("/assets", os.DirFS("./public")))
```

---

## Capturing `RawBody`

For webhook HMAC verification or custom signature checks where you still want downstream handlers to decode JSON, attach `forest.RawBody(maxBytes...)`:

```go
r.POST("/webhooks/incoming", forest.Handle(c.HandleDelivery)).
	Use(forest.RawBody(2 << 20)) // buffers up to 2 MB and restores req.Body

// Inside a guard or handler:
rawBytes := ctx.RawBody()
```

---

## MVC Views (`html/template`)

Forest includes a built-in `ViewEngine` supporting `embed.FS` for production (`NewViews`) and directory hot-reload for development (`NewViewsDir`):

```go
// Production (embedded):
// views, err := forest.NewViews(embeddedTemplatesFS, funcMap, "views/*.html")

// Development (hot-reloads templates on every render when reload == true):
views, err := forest.NewViewsDir("./templates", template.FuncMap{
	"upper": strings.ToUpper,
}, true, "*.html")

if err != nil { return err }
app := forest.New(mods, forest.WithViews(views))
r := app.Router()

// Render a standalone template:
r.GET("/hello", func(ctx *forest.Ctx) error {
	return ctx.Render(http.StatusOK, "hello.html", map[string]any{"Name": "Forest"})
})

// Render a view inside a shared layout (injects rendered view as {{.Content}}):
r.GET("/dashboard", func(ctx *forest.Ctx) error {
	return ctx.RenderLayout(http.StatusOK, "layout.html", "dashboard.html", map[string]any{
		"Title": "Dashboard",
	})
})
```

---

## Group-Based Serialization

Control which struct fields are exposed per endpoint using `serialize:"-"` (always excluded) and `groups:"..."` tags, paired with `forest.SerializeInterceptor(groups...)`, `forest.Serialize`, or `ctx.JSONGroup`:

```go
type User struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	Email        string `json:"email" groups:"self,admin"`
	InternalNote string `json:"internal_note" groups:"admin"`
	PasswordHash string `json:"password_hash" serialize:"-"`
}

// Public endpoint: returns only id & name
r.GET("/users/:id", forest.Handle(c.Get)).
	Interceptors(forest.SerializeInterceptor("public"))

// Admin endpoint: returns id, name, email, and internal_note (never password_hash)
r.GET("/admin/users/:id", forest.Handle(c.Get)).
	Guards(auth.AuthGuard("jwt"), auth.RolesGuard("admin")).
	Interceptors(forest.SerializeInterceptor("admin"))
```

With group serialization active, ungrouped fields are included unless excluded by `json:"-"` or `serialize:"-"`. Ordinary JSON encoding does not understand `serialize`. Omit private data from response models altogether when no endpoint should return it.

---

## OpenAPI 3.1 & Interactive `/docs`

[Verify your generated OpenAPI contract](/docs/http-controllers/openapi).

Enable `forest.WithOpenAPI` to generate the OpenAPI 3.1.0 document from typed handlers, validation tags and route metadata. The explorer at `/docs` lets readers send real requests against the running service.

```go
app := forest.New(mods,
	forest.WithOpenAPI(forest.OpenAPIConfig{
		Title:       "Timber API",
		Version:     "1.0.0",
		Description: "Auto-generated from Forest controllers and typed DTOs.",
		SpecPath:    "/openapi.json", // default
		DocsPath:    "/docs",         // default
		SecuritySchemes: map[string]map[string]any{
			"customAuth": {"type": "apiKey", "in": "header", "name": "X-Custom-Token"},
		},
	}),
)
```

Enrich individual routes via `RouteBuilder`:

```go
r.POST("/orders", forest.Handle(c.CreateOrder)).
	Summary("Create an order").
	Description("Validates inventory and creates a pending order.").
	Tags("Orders").
	Security("bearerAuth").
	Response(http.StatusConflict, "Insufficient inventory").
	Deprecated()
```

Routes with attached guards automatically declare `bearerAuth` in OpenAPI unless overridden with `.Security(...)`.
