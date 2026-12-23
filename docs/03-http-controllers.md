# HTTP, Controllers & Versioning

Forest's HTTP layer pairs a fast segment-trie router with **typed generic handlers**, automatic struct-tag binding and validation, multi-mode API versioning, signed URLs and cookies, compression, multipart file uploads, streaming, MVC templates, response serialization, and zero-config OpenAPI 3.1 documentation.

---

## Controllers & Routing

Controllers implement `forest.Controller` (and optionally `forest.PrefixedController`), or can be plain functions via `forest.ControllerFunc`:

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

Forest's generic handlers eliminate manual JSON decoding, query parsing, validation boilerplate, and OpenAPI schema duplication:

| Helper | Signature | Default Success Status |
| --- | --- | --- |
| `forest.Handle[Req, Res]` | `func(ctx *forest.Ctx, req Req) (Res, error)` | `201 Created` for `POST`, `200 OK` otherwise |
| `forest.HandleNoBody[Res]` | `func(ctx *forest.Ctx) (Res, error)` | `200 OK` |
| `forest.HandleVoid[Req]` | `func(ctx *forest.Ctx, req Req) error` | `204 No Content` |

### Struct-Tag Binding

A single `Req` struct can bind fields from **path params, query params (with `default`), HTTP headers, and JSON request bodies** simultaneously:

```go
type UpdateTaskReq struct {
	ID       int64    `path:"id" validate:"required,gt=0"`
	Locale   string   `header:"Accept-Language"`
	DryRun   bool     `query:"dry_run" default:"false"`
	Tags     []string `query:"tags"` // comma-separated, e.g. ?tags=go,api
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
| `omitempty` | Skips remaining rules when zero | `validate:"omitempty,url"` |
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

Generate tamper-proof, optionally expiring links (like Laravel's `URL::temporarySignedRoute`) for email verification, password resets, or time-limited file downloads:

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

Sign and verify cookies with HMAC-SHA256 (supporting zero-downtime secret rotation) and clear them cleanly:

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

Forest validates multipart uploads directly on `*forest.Ctx` with size limits, file-count limits, extension allow-lists, and optional magic-byte MIME sniffing (`SniffMIME: true` uses `http.DetectContentType` instead of trusting client headers).

```go
// 1. Single file upload
file, err := ctx.File("avatar", forest.FileUploadConfig{
	MaxSize:     5 << 20, // 5 MB
	AllowedMIME: []string{"image/png", "image/jpeg", "image/webp"},
	AllowedExts: []string{".png", ".jpg", ".jpeg", ".webp"},
	SniffMIME:   true,
})
if err != nil {
	return err // returns 400 or 422 automatically
}
savedPath, err := file.SaveTo("./uploads/avatars")

// 2. Multiple files from one field
docs, err := ctx.Files("attachments", forest.FileUploadConfig{MaxCount: 5, MaxSize: 10 << 20})

// 3. Multiple named fields with independent rules
fields, err := ctx.FileFields(
	forest.FileFieldSpec{Name: "cover", MaxCount: 1, Required: true, Config: forest.FileUploadConfig{AllowedMIME: []string{"image/*"}, SniffMIME: true}},
	forest.FileFieldSpec{Name: "gallery", MaxCount: 10},
)

// 4. Any multipart field name
allFiles, err := ctx.AnyFiles(forest.FileUploadConfig{MaxCount: 10})

// 5. Zero-buffer streaming upload (for large files / direct S3 piping)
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
r.POST("/webhooks/stripe", forest.Handle(c.HandleStripe)).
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

app := forest.New(mods, forest.WithViews(views))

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
	Interceptors(forest.SerializeInterceptor("admin"))
```

Fields without a `groups` tag are always included unless excluded by `json:"-"` or `serialize:"-"`.

---

## OpenAPI 3.1 & Interactive `/docs`

Enable `forest.WithOpenAPI` to automatically generate an OpenAPI 3.1.0 spec from your typed `Handle[Req, Res]` routes, validation tags, and route metadata, plus a zero-dependency vanilla interactive Try-It-Out UI at `/docs`:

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
