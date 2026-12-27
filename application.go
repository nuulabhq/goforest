package forest

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"time"
)

/* ───────────────────────── 1. Response Compression (Gzip & Deflate) ───────────────────────── */

// CompressConfig configures automatic HTTP response compression.
// By default it negotiates built-in gzip and deflate; optional adapters such as
// Brotli ("br") and Zstandard ("zstd") can be supplied via Encoders.
type CompressConfig struct {
	// Level is the built-in gzip/deflate compression level (default gzip.DefaultCompression).
	Level int
	// MinSize skips compressing bodies smaller than MinSize bytes (default 1024).
	MinSize int
	// Filter optionally decides per-request whether to compress (return false to skip).
	Filter func(ctx *Ctx) bool
	// Encoders registers optional response content-encoding adapters (for example
	// codec/brotli or codec/zstd) alongside or overriding built-in gzip/deflate.
	// On equal client q-values, preference follows this slice order before built-ins.
	Encoders []ResponseEncoder
	// DisableDefaults disables built-in gzip and deflate so only Encoders are negotiated.
	DisableDefaults bool
}

// Compress automatically compresses eligible responses based on the client's
// `Accept-Encoding` header (with RFC 9110 q-value negotiation), skipping SSE streams,
// NDJSON streams, no-transform/chunked streams, byte-range responses, WebSockets,
// already-encoded responses, and small bodies.
func Compress(cfg ...CompressConfig) Middleware {
	c := CompressConfig{Level: gzip.DefaultCompression, MinSize: 1024}
	if len(cfg) > 0 {
		c = cfg[0]
		if c.Level == 0 {
			c.Level = gzip.DefaultCompression
		}
		if c.MinSize < 0 {
			c.MinSize = 0
		}
	}
	encoders := buildResponseEncoders(c)

	return func(next HandlerFunc) HandlerFunc {
		return func(ctx *Ctx) error {
			if len(encoders) == 0 ||
				ctx.Method() == http.MethodHead ||
				strings.EqualFold(ctx.Header("Upgrade"), "websocket") ||
				strings.Contains(ctx.Header("Accept"), "text/event-stream") ||
				(c.Filter != nil && !c.Filter(ctx)) {
				return next(ctx)
			}
			encoder := negotiateResponseEncoder(ctx.Header("Accept-Encoding"), encoders)
			if encoder == nil {
				return next(ctx)
			}

			var cw *compressResponseWriter
			ctx.WrapResponseWriter(func(w http.ResponseWriter) http.ResponseWriter {
				cw = &compressResponseWriter{
					ResponseWriter: w,
					encoder:        encoder,
					minSize:        c.MinSize,
					status:         http.StatusOK,
				}
				return cw
			})

			err := next(ctx)
			if cw != nil {
				cw.finish()
			}
			return err
		}
	}
}

type compressResponseWriter struct {
	http.ResponseWriter
	encoder  ResponseEncoder
	minSize  int
	status   int
	wroteHdr bool
	bypass   bool
	buf      bytes.Buffer
	zw       io.WriteCloser
}

func (g *compressResponseWriter) WriteHeader(code int) {
	if g.wroteHdr {
		return
	}
	g.status = code
	g.wroteHdr = true
	h := g.Header()
	ct := strings.ToLower(h.Get("Content-Type"))
	cc := strings.ToLower(h.Get("Cache-Control"))
	if g.bypass ||
		code < http.StatusOK ||
		code == http.StatusNoContent ||
		code == http.StatusNotModified ||
		code == http.StatusPartialContent ||
		strings.Contains(ct, "text/event-stream") ||
		strings.Contains(ct, "application/x-ndjson") ||
		strings.Contains(cc, "no-transform") ||
		h.Get("Content-Encoding") != "" ||
		h.Get("Content-Range") != "" {
		g.bypass = true
		g.ResponseWriter.WriteHeader(code)
	}
}

func (g *compressResponseWriter) Write(p []byte) (int, error) {
	if !g.wroteHdr {
		g.WriteHeader(http.StatusOK)
	}
	if g.bypass {
		return g.ResponseWriter.Write(p)
	}
	if g.zw != nil {
		return g.zw.Write(p)
	}
	g.buf.Write(p)
	if g.buf.Len() >= g.minSize {
		if err := g.startCompress(); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

func (g *compressResponseWriter) Flush() {
	if !g.wroteHdr {
		g.WriteHeader(http.StatusOK)
	}
	if g.zw != nil {
		if fl, ok := g.zw.(interface{ Flush() error }); ok {
			_ = fl.Flush()
		}
	} else if !g.bypass && g.buf.Len() > 0 {
		g.bypass = true
		g.ResponseWriter.WriteHeader(g.status)
		_, _ = g.ResponseWriter.Write(g.buf.Bytes())
		g.buf.Reset()
	} else if !g.bypass && g.wroteHdr {
		// Explicit early flush (for example streaming responses) opts out of buffering.
		g.bypass = true
		g.ResponseWriter.WriteHeader(g.status)
	}
	if fl, ok := g.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (g *compressResponseWriter) Unwrap() http.ResponseWriter {
	return g.ResponseWriter
}

func (g *compressResponseWriter) startCompress() error {
	h := g.Header()
	h.Del("Content-Length")
	h.Del("Accept-Ranges")
	weakenStrongETag(h)
	h.Set("Content-Encoding", g.encoder.Encoding())
	addVaryHeader(h, "Accept-Encoding")
	w, err := g.encoder.NewWriter(g.ResponseWriter)
	if err != nil {
		// Fall back to uncompressed output if encoder initialization fails.
		h.Del("Content-Encoding")
		g.bypass = true
		g.ResponseWriter.WriteHeader(g.status)
		if g.buf.Len() > 0 {
			_, writeErr := g.ResponseWriter.Write(g.buf.Bytes())
			g.buf.Reset()
			return writeErr
		}
		return nil
	}
	g.ResponseWriter.WriteHeader(g.status)
	g.zw = w
	if g.buf.Len() > 0 {
		if _, err := g.zw.Write(g.buf.Bytes()); err != nil {
			return err
		}
		g.buf.Reset()
	}
	return nil
}

func (g *compressResponseWriter) finish() {
	if g.zw != nil {
		_ = g.zw.Close()
		g.bypass = true
		return
	}
	if !g.bypass && g.buf.Len() > 0 {
		g.ResponseWriter.WriteHeader(g.status)
		_, _ = g.ResponseWriter.Write(g.buf.Bytes())
		g.buf.Reset()
	} else if !g.bypass && g.wroteHdr {
		g.ResponseWriter.WriteHeader(g.status)
	}
	// Any post-middleware writes (e.g. ExceptionFilter formatting an error) pass straight through.
	g.bypass = true
}

/* ───────────────────────── 2. File Uploads & Streaming Files ───────────────────────── */

// FileUploadConfig validates uploaded multipart files (NestJS ParseFilePipe style).
type FileUploadConfig struct {
	MaxSize     int64    // max bytes per file (default 10MB)
	MaxCount    int      // max number of files (0 = unlimited)
	AllowedMIME []string // e.g. []string{"image/png", "image/jpeg", "application/pdf"}
	AllowedExts []string // e.g. []string{".png", ".jpg", ".pdf"}
	SniffMIME   bool     // always sniff magic bytes with http.DetectContentType instead of trusting header
}

// FileFieldSpec defines one named field for multi-field uploads (NestJS FileFieldsInterceptor).
type FileFieldSpec struct {
	Name     string
	MaxCount int
	Required bool
	Config   FileUploadConfig
}

// UploadedFile wraps a validated multipart file upload.
type UploadedFile struct {
	Field       string
	Filename    string
	Size        int64
	ContentType string
	Header      *multipart.FileHeader
}

// StreamedPart represents a single multipart file part read directly from the request stream
// without buffering the entire upload in memory or temporary files.
type StreamedPart struct {
	Field       string
	Filename    string
	ContentType string
	Reader      io.Reader
}

// Open returns a reader for the uploaded file contents.
func (f *UploadedFile) Open() (multipart.File, error) { return f.Header.Open() }

// Bytes reads the full contents of the uploaded file.
func (f *UploadedFile) Bytes() ([]byte, error) {
	rc, err := f.Header.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// SaveTo safely writes the uploaded file into dir using its sanitized base filename.
func (f *UploadedFile) SaveTo(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	safeName := filepath.Base(f.Filename)
	if safeName == "" || safeName == "." || safeName == ".." {
		return "", BadRequest("invalid upload filename")
	}
	dstPath := filepath.Join(dir, safeName)
	src, err := f.Header.Open()
	if err != nil {
		return "", err
	}
	defer src.Close()
	dst, err := os.Create(dstPath)
	if err != nil {
		return "", err
	}
	defer dst.Close()
	if _, err := io.Copy(dst, src); err != nil {
		return "", err
	}
	return dstPath, nil
}

// File parses and validates a single uploaded file from a multipart/form-data field.
func (c *Ctx) File(field string, cfg ...FileUploadConfig) (*UploadedFile, error) {
	files, err := c.Files(field, cfg...)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, BadRequest("missing uploaded file %q", field)
	}
	return files[0], nil
}

// Files parses and validates all uploaded files for a multipart/form-data field.
func (c *Ctx) Files(field string, cfg ...FileUploadConfig) ([]*UploadedFile, error) {
	opt := normalizeUploadConfig(cfg...)
	if err := c.Request().ParseMultipartForm(opt.MaxSize); err != nil {
		return nil, BadRequest("invalid multipart form: %v", err)
	}
	if c.Request().MultipartForm == nil || len(c.Request().MultipartForm.File[field]) == 0 {
		return nil, BadRequest("missing uploaded file field %q", field)
	}
	return validateFileHeaders(field, c.Request().MultipartForm.File[field], opt)
}

// FileFields parses and validates files across multiple named multipart fields
// (NestJS FileFieldsInterceptor equivalent).
func (c *Ctx) FileFields(specs ...FileFieldSpec) (map[string][]*UploadedFile, error) {
	var maxMem int64 = 10 << 20
	for _, sp := range specs {
		if sp.Config.MaxSize > maxMem {
			maxMem = sp.Config.MaxSize
		}
	}
	if err := c.Request().ParseMultipartForm(maxMem); err != nil {
		return nil, BadRequest("invalid multipart form: %v", err)
	}
	res := make(map[string][]*UploadedFile, len(specs))
	for _, sp := range specs {
		var fhs []*multipart.FileHeader
		if c.Request().MultipartForm != nil {
			fhs = c.Request().MultipartForm.File[sp.Name]
		}
		if len(fhs) == 0 {
			if sp.Required {
				return nil, BadRequest("missing required file field %q", sp.Name)
			}
			continue
		}
		opt := normalizeUploadConfig(sp.Config)
		if sp.MaxCount > 0 {
			opt.MaxCount = sp.MaxCount
		}
		validated, err := validateFileHeaders(sp.Name, fhs, opt)
		if err != nil {
			return nil, err
		}
		res[sp.Name] = validated
	}
	return res, nil
}

// AnyFiles parses and validates uploaded files from any multipart field name
// (NestJS AnyFilesInterceptor equivalent).
func (c *Ctx) AnyFiles(cfg ...FileUploadConfig) ([]*UploadedFile, error) {
	opt := normalizeUploadConfig(cfg...)
	if err := c.Request().ParseMultipartForm(opt.MaxSize); err != nil {
		return nil, BadRequest("invalid multipart form: %v", err)
	}
	if c.Request().MultipartForm == nil || len(c.Request().MultipartForm.File) == 0 {
		return nil, nil
	}
	var all []*UploadedFile
	for field, fhs := range c.Request().MultipartForm.File {
		fieldOpt := opt
		fieldOpt.MaxCount = 0
		validated, err := validateFileHeaders(field, fhs, fieldOpt)
		if err != nil {
			return nil, err
		}
		all = append(all, validated...)
		if opt.MaxCount > 0 && len(all) > opt.MaxCount {
			return nil, UnprocessableEntity("too many uploaded files (max %d)", opt.MaxCount)
		}
	}
	return all, nil
}

// StreamFiles iterates multipart file parts directly from the HTTP request stream
// without buffering full payloads in memory or temporary files.
func (c *Ctx) StreamFiles(fn func(part *StreamedPart) error) error {
	mr, err := c.Request().MultipartReader()
	if err != nil {
		return BadRequest("invalid multipart stream: %v", err)
	}
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return BadRequest("multipart stream error: %v", err)
		}
		if p.FileName() == "" {
			_ = p.Close()
			continue
		}
		err = fn(&StreamedPart{
			Field:       p.FormName(),
			Filename:    p.FileName(),
			ContentType: p.Header.Get("Content-Type"),
			Reader:      p,
		})
		_ = p.Close()
		if err != nil {
			return err
		}
	}
}

func normalizeUploadConfig(cfg ...FileUploadConfig) FileUploadConfig {
	opt := FileUploadConfig{MaxSize: 10 << 20}
	if len(cfg) > 0 {
		opt = cfg[0]
		if opt.MaxSize <= 0 {
			opt.MaxSize = 10 << 20
		}
	}
	return opt
}

func validateFileHeaders(field string, fhs []*multipart.FileHeader, opt FileUploadConfig) ([]*UploadedFile, error) {
	if opt.MaxCount > 0 && len(fhs) > opt.MaxCount {
		return nil, UnprocessableEntity("field %q exceeds max file count %d", field, opt.MaxCount)
	}
	out := make([]*UploadedFile, 0, len(fhs))
	for _, fh := range fhs {
		if fh.Size > opt.MaxSize {
			return nil, UnprocessableEntity("file %q exceeds max size %d bytes", fh.Filename, opt.MaxSize)
		}
		ct := fh.Header.Get("Content-Type")
		if ct == "" || opt.SniffMIME {
			if rc, err := fh.Open(); err == nil {
				var sniff [512]byte
				n, _ := rc.Read(sniff[:])
				_ = rc.Close()
				ct = http.DetectContentType(sniff[:n])
			}
		}
		if len(opt.AllowedMIME) > 0 && !matchAnyMIME(ct, opt.AllowedMIME) {
			return nil, UnprocessableEntity("file %q has disallowed content type %q", fh.Filename, ct)
		}
		if len(opt.AllowedExts) > 0 {
			ext := strings.ToLower(filepath.Ext(fh.Filename))
			allowed := false
			for _, a := range opt.AllowedExts {
				if strings.EqualFold(a, ext) {
					allowed = true
					break
				}
			}
			if !allowed {
				return nil, UnprocessableEntity("file %q has disallowed extension %q", fh.Filename, ext)
			}
		}
		out = append(out, &UploadedFile{
			Field:       field,
			Filename:    fh.Filename,
			Size:        fh.Size,
			ContentType: ct,
			Header:      fh,
		})
	}
	return out, nil
}

func matchAnyMIME(got string, allowed []string) bool {
	base, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(got)), ";")
	for _, a := range allowed {
		a = strings.ToLower(strings.TrimSpace(a))
		if a == base {
			return true
		}
		if strings.HasSuffix(a, "/*") && strings.HasPrefix(base, strings.TrimSuffix(a, "*")) {
			return true
		}
	}
	return false
}

// SendFile streams a file from disk with Range, ETag/Last-Modified, and Content-Type support.
func (c *Ctx) SendFile(filePath string) error {
	f, err := os.Open(filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return NotFound("file not found")
		}
		return err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || stat.IsDir() {
		return NotFound("file not found")
	}
	http.ServeContent(&c.res, c.Request(), stat.Name(), stat.ModTime(), f)
	return nil
}

// Download streams a file as an attachment with Content-Disposition header.
func (c *Ctx) Download(filePath, downloadName string) error {
	if downloadName == "" {
		downloadName = filepath.Base(filePath)
	}
	safe := strings.ReplaceAll(filepath.Base(downloadName), `"`, "")
	c.SetHeader("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safe))
	return c.SendFile(filePath)
}

// Static returns a RouteHandler serving static files from any fs.FS (e.g. os.DirFS or embed.FS)
// mounted at a wildcard route like `r.GET("/assets/*filepath", forest.Static("/assets", fsys))`.
// It applies DefaultStaticConfig (directory listing disabled, hidden dotfiles denied,
// index.html enabled, ETag and byte ranges enabled). Use StaticWithConfig or MountStatic
// to configure directory listings, dotfiles, cache policy, ranges, or SPA fallback.
func Static(prefix string, fsys fs.FS) HandlerFunc {
	return StaticWithConfig(prefix, fsys, DefaultStaticConfig())
}

/* ───────────────────────── 3. HTML View Engine (MVC Templates) ───────────────────────── */

// ViewEngine renders server-side html/template views (NestJS MVC equivalent).
type ViewEngine struct {
	mu       sync.RWMutex
	tmpl     *template.Template
	dir      string
	funcMap  template.FuncMap
	patterns []string
	reload   bool
}

// NewViews parses html/template files from fsys matching patterns (e.g. "views/*.html").
func NewViews(fsys fs.FS, funcMap template.FuncMap, patterns ...string) (*ViewEngine, error) {
	t := template.New("")
	if funcMap != nil {
		t = t.Funcs(funcMap)
	}
	parsed, err := t.ParseFS(fsys, patterns...)
	if err != nil {
		return nil, fmt.Errorf("forest: parse view templates: %w", err)
	}
	return &ViewEngine{tmpl: parsed}, nil
}

// NewViewsDir parses html/template files from a local directory. When reload is true
// (recommended in development), templates are re-parsed on each render so edits appear immediately.
func NewViewsDir(dir string, funcMap template.FuncMap, reload bool, patterns ...string) (*ViewEngine, error) {
	ve := &ViewEngine{
		dir:      dir,
		funcMap:  funcMap,
		patterns: append([]string(nil), patterns...),
		reload:   reload,
	}
	if _, err := ve.loadTemplates(); err != nil {
		return nil, err
	}
	return ve, nil
}

func (ve *ViewEngine) loadTemplates() (*template.Template, error) {
	ve.mu.RLock()
	if !ve.reload && ve.tmpl != nil {
		t := ve.tmpl
		ve.mu.RUnlock()
		return t, nil
	}
	ve.mu.RUnlock()

	t := template.New("")
	if ve.funcMap != nil {
		t = t.Funcs(ve.funcMap)
	}
	parsed, err := t.ParseFS(os.DirFS(ve.dir), ve.patterns...)
	if err != nil {
		return nil, fmt.Errorf("forest: parse view templates: %w", err)
	}
	ve.mu.Lock()
	ve.tmpl = parsed
	ve.mu.Unlock()
	return parsed, nil
}

// Render executes templateName with data and writes HTML with status.
func (c *Ctx) Render(status int, templateName string, data any) error {
	ve, err := Inject[*ViewEngine](c)
	if err != nil || ve == nil {
		return InternalServerError("view engine not configured (use forest.WithViews)")
	}
	tmpl, err := ve.loadTemplates()
	if err != nil {
		return InternalServerError("%v", err)
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, templateName, data); err != nil {
		return InternalServerError("template %q render failed: %v", templateName, err)
	}
	return c.HTML(status, buf.String())
}

// RenderLayout renders viewName into a template.HTML fragment and injects it as "Content"
// (alongside "Data" or merged map keys) into layoutName.
func (c *Ctx) RenderLayout(status int, layoutName, viewName string, data any) error {
	ve, err := Inject[*ViewEngine](c)
	if err != nil || ve == nil {
		return InternalServerError("view engine not configured (use forest.WithViews)")
	}
	tmpl, err := ve.loadTemplates()
	if err != nil {
		return InternalServerError("%v", err)
	}
	var bodyBuf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&bodyBuf, viewName, data); err != nil {
		return InternalServerError("template %q render failed: %v", viewName, err)
	}
	layoutData := map[string]any{
		"Content": template.HTML(bodyBuf.String()),
		"Data":    data,
	}
	if m, ok := data.(map[string]any); ok {
		for k, v := range m {
			if k != "Content" {
				layoutData[k] = v
			}
		}
	}
	var outBuf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&outBuf, layoutName, layoutData); err != nil {
		return InternalServerError("layout %q render failed: %v", layoutName, err)
	}
	return c.HTML(status, outBuf.String())
}

/* ───────────────────────── 4. Group-Based Serialization (ClassSerializerInterceptor) ───────────────────────── */

const serializeGroupsLocalKey = "__forest_serialize_groups"

type serializeInterceptorConfig struct {
	groups []string
}

// SerializeInterceptor automatically projects JSON responses through Serialize(payload, groups...)
// for all handlers on a route, controller, or app (NestJS ClassSerializerInterceptor equivalent).
func SerializeInterceptor(groups ...string) Interceptor {
	cfg := serializeInterceptorConfig{groups: append([]string(nil), groups...)}
	return InterceptorFunc(func(ctx *Ctx, next HandlerFunc) error {
		ctx.Set(serializeGroupsLocalKey, cfg)
		return next(ctx)
	})
}

// Serialize projects v into a map/slice respecting `serialize:"-"` (or `serialize:"exclude"`)
// and `groups:"public,admin"` struct tags (NestJS @Exclude() / @Expose({ groups: [...] }) equivalent).
// Fields without a `groups` tag are always included unless excluded by `json:"-"` or `serialize:"-"`.
// Fields with `groups:"..."` are included only when at least one requested group matches.
func Serialize(v any, groups ...string) any {
	allowed := make(map[string]bool, len(groups))
	for _, g := range groups {
		allowed[g] = true
	}
	return serializeValue(reflect.ValueOf(v), allowed)
}

func serializeValue(rv reflect.Value, allowed map[string]bool) any {
	if !rv.IsValid() {
		return nil
	}
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	if rv.Type() == reflect.TypeOf(time.Time{}) {
		return rv.Interface()
	}
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		out := make([]any, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			out[i] = serializeValue(rv.Index(i), allowed)
		}
		return out
	case reflect.Map:
		if rv.IsNil() {
			return nil
		}
		if rv.Type().Key().Kind() == reflect.String {
			out := make(map[string]any, rv.Len())
			iter := rv.MapRange()
			for iter.Next() {
				out[iter.Key().String()] = serializeValue(iter.Value(), allowed)
			}
			return out
		}
		return rv.Interface()
	case reflect.Struct:
		rt := rv.Type()
		out := make(map[string]any, rt.NumField())
		// First pass: flatten anonymous embedded structs (e.g. orm.Model) just like encoding/json.
		for i := 0; i < rt.NumField(); i++ {
			sf := rt.Field(i)
			if !sf.IsExported() || !sf.Anonymous {
				continue
			}
			jsonTag := sf.Tag.Get("json")
			if jsonTag != "" {
				continue
			}
			if sTag := strings.TrimSpace(sf.Tag.Get("serialize")); sTag == "-" || strings.EqualFold(sTag, "exclude") {
				continue
			}
			fv := rv.Field(i)
			ft := sf.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct && ft != reflect.TypeOf(time.Time{}) {
				if embedded, ok := serializeValue(fv, allowed).(map[string]any); ok {
					for k, v := range embedded {
						out[k] = v
					}
				}
			}
		}
		// Second pass: explicit (non-anonymous or explicitly json-named) fields override embedded fields.
		for i := 0; i < rt.NumField(); i++ {
			sf := rt.Field(i)
			if !sf.IsExported() {
				continue
			}
			jsonTag := sf.Tag.Get("json")
			if sf.Anonymous && jsonTag == "" {
				ft := sf.Type
				for ft.Kind() == reflect.Pointer {
					ft = ft.Elem()
				}
				if ft.Kind() == reflect.Struct && ft != reflect.TypeOf(time.Time{}) {
					continue
				}
			}
			if jsonTag == "-" {
				continue
			}
			if sTag := strings.TrimSpace(sf.Tag.Get("serialize")); sTag == "-" || strings.EqualFold(sTag, "exclude") {
				continue
			}
			if gTag := sf.Tag.Get("groups"); gTag != "" {
				matched := false
				for _, g := range strings.Split(gTag, ",") {
					if allowed[strings.TrimSpace(g)] {
						matched = true
						break
					}
				}
				if !matched {
					continue
				}
			}
			name, opts, _ := strings.Cut(jsonTag, ",")
			if name == "" {
				name = sf.Name
			}
			fv := rv.Field(i)
			if strings.Contains(opts, "omitempty") && fv.IsZero() {
				continue
			}
			out[name] = serializeValue(fv, allowed)
		}
		return out
	default:
		return rv.Interface()
	}
}

// JSONGroup writes a group-filtered JSON response using Serialize(payload, groups...).
func (c *Ctx) JSONGroup(status int, payload any, groups ...string) error {
	return c.writeJSONRaw(status, Serialize(payload, groups...))
}

/* ───────────────────────── 5. Pluggable Health Checks (@nestjs/terminus) ───────────────────────── */

// HealthIndicator checks the readiness of a single dependency (DB, Redis, queue, etc.).
type HealthIndicator struct {
	Name  string
	Check func(ctx context.Context) error
}

// HealthCheck creates a named HealthIndicator.
func HealthCheck(name string, fn func(ctx context.Context) error) HealthIndicator {
	return HealthIndicator{Name: name, Check: fn}
}

// MemoryHealthCheck fails when Go heap allocation exceeds maxHeapBytes
// (NestJS Terminus MemoryHealthIndicator equivalent).
func MemoryHealthCheck(maxHeapBytes uint64) HealthIndicator {
	return HealthIndicator{
		Name: "memory_heap",
		Check: func(_ context.Context) error {
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			if maxHeapBytes > 0 && ms.HeapAlloc > maxHeapBytes {
				return fmt.Errorf("heap allocation %d bytes exceeds limit %d bytes", ms.HeapAlloc, maxHeapBytes)
			}
			return nil
		},
	}
}

// GoroutineHealthCheck fails when active goroutines exceed maxGoroutines.
func GoroutineHealthCheck(maxGoroutines int) HealthIndicator {
	return HealthIndicator{
		Name: "goroutines",
		Check: func(_ context.Context) error {
			n := runtime.NumGoroutine()
			if maxGoroutines > 0 && n > maxGoroutines {
				return fmt.Errorf("active goroutines %d exceeds limit %d", n, maxGoroutines)
			}
			return nil
		},
	}
}

// HTTPPingHealthCheck verifies an upstream HTTP URL responds with 2xx or 3xx
// (NestJS Terminus HttpHealthIndicator equivalent).
func HTTPPingHealthCheck(name, targetURL string, timeout ...time.Duration) HealthIndicator {
	to := 3 * time.Second
	if len(timeout) > 0 && timeout[0] > 0 {
		to = timeout[0]
	}
	client := &http.Client{Timeout: to}
	return HealthIndicator{
		Name: name,
		Check: func(ctx context.Context) error {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
			if err != nil {
				return err
			}
			resp, err := client.Do(req)
			if err != nil {
				return err
			}
			_ = resp.Body.Close()
			if resp.StatusCode >= 400 {
				return fmt.Errorf("upstream %s returned HTTP %d", targetURL, resp.StatusCode)
			}
			return nil
		},
	}
}

// DBHealthCheck verifies a database connection pool (*sql.DB or any type
// implementing PingContext(context.Context) error) is reachable within timeout.
func DBHealthCheck(name string, db interface{ PingContext(context.Context) error }, timeout ...time.Duration) HealthIndicator {
	if name == "" {
		name = "database"
	}
	to := 2 * time.Second
	if len(timeout) > 0 && timeout[0] > 0 {
		to = timeout[0]
	}
	return HealthIndicator{
		Name: name,
		Check: func(ctx context.Context) error {
			if db == nil {
				return fmt.Errorf("database handle is nil")
			}
			pctx, cancel := context.WithTimeout(ctx, to)
			defer cancel()
			return db.PingContext(pctx)
		},
	}
}

// PingHealthCheck verifies any dependency implementing Ping(context.Context) error
// (such as Redis, cache stores, or microservices) is reachable within timeout.
func PingHealthCheck(name string, pinger interface{ Ping(context.Context) error }, timeout ...time.Duration) HealthIndicator {
	if name == "" {
		name = "dependency"
	}
	to := 2 * time.Second
	if len(timeout) > 0 && timeout[0] > 0 {
		to = timeout[0]
	}
	return HealthIndicator{
		Name: name,
		Check: func(ctx context.Context) error {
			if pinger == nil {
				return fmt.Errorf("pinger is nil")
			}
			pctx, cancel := context.WithTimeout(ctx, to)
			defer cancel()
			return pinger.Ping(pctx)
		},
	}
}

// DiskHealthCheck verifies the filesystem containing dirPath has at least
// minFreeBytes available (NestJS Terminus DiskHealthIndicator equivalent).
func DiskHealthCheck(name, dirPath string, minFreeBytes uint64) HealthIndicator {
	if name == "" {
		name = "disk"
	}
	if dirPath == "" {
		dirPath = "/"
	}
	return HealthIndicator{
		Name: name,
		Check: func(_ context.Context) error {
			avail, err := availableDiskBytes(dirPath)
			if err != nil {
				return fmt.Errorf("statfs %s: %w", dirPath, err)
			}
			if minFreeBytes > 0 && avail < minFreeBytes {
				return fmt.Errorf("available disk %d bytes on %s below minimum %d bytes", avail, dirPath, minFreeBytes)
			}
			return nil
		},
	}
}

func runHealthIndicators(ctx context.Context, indicators []HealthIndicator) (bool, map[string]any) {
	if len(indicators) == 0 {
		return true, nil
	}
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		healthy = true
		results = make(map[string]any, len(indicators))
	)
	for _, ind := range indicators {
		wg.Add(1)
		go func(hi HealthIndicator) {
			defer wg.Done()
			start := time.Now()
			err := hi.Check(checkCtx)
			ms := float64(time.Since(start).Microseconds()) / 1000.0
			mu.Lock()
			if err != nil {
				healthy = false
				results[hi.Name] = map[string]any{
					"status":     "down",
					"error":      err.Error(),
					"latency_ms": ms,
				}
			} else {
				results[hi.Name] = map[string]any{
					"status":     "up",
					"latency_ms": ms,
				}
			}
			mu.Unlock()
		}(ind)
	}
	wg.Wait()
	return healthy, results
}

/* ───────────────────────── 6. API Versioning (URI / Header / MediaType / Custom) ───────────────────────── */

// VersioningType selects how API versions are extracted from incoming HTTP requests.
type VersioningType string

const (
	VersionURI       VersioningType = "uri"
	VersionHeader    VersioningType = "header"
	VersionMediaType VersioningType = "media_type"
	VersionCustom    VersioningType = "custom"

	// VersionNeutral marks a route, router group, or DefaultVersion as accessible
	// regardless of API version (NestJS VERSION_NEUTRAL equivalent).
	VersionNeutral = "__forest_version_neutral__"
)

// VersioningConfig configures Forest API versioning (NestJS app.enableVersioning equivalent).
type VersioningConfig struct {
	Type           VersioningType
	Prefix         string // URI prefix (default "v", e.g. "/v1/users")
	Header         string // Header name for VersionHeader (default "X-API-Version")
	MediaTypeKey   string // Accept parameter key for VersionMediaType (default "v=")
	DefaultVersion string
	Extractor      func(r *http.Request) string // for VersionCustom
}

func extractRequestVersion(c *Ctx, cfg *VersioningConfig) string {
	if cfg == nil || cfg.Type == VersionURI {
		return ""
	}
	switch cfg.Type {
	case VersionHeader:
		hdr := cfg.Header
		if hdr == "" {
			hdr = "X-API-Version"
		}
		if v := strings.TrimSpace(c.Header(hdr)); v != "" {
			return v
		}
	case VersionMediaType:
		key := cfg.MediaTypeKey
		if key == "" {
			key = "v="
		}
		accept := c.Header("Accept")
		for _, part := range strings.Split(accept, ";") {
			part = strings.TrimSpace(part)
			if strings.HasPrefix(part, key) {
				v := strings.TrimSpace(strings.TrimPrefix(part, key))
				if comma := strings.IndexByte(v, ','); comma >= 0 {
					v = strings.TrimSpace(v[:comma])
				}
				return v
			}
		}
	case VersionCustom:
		if cfg.Extractor != nil {
			if v := strings.TrimSpace(cfg.Extractor(c.Request())); v != "" {
				return v
			}
		}
	}
	return cfg.DefaultVersion
}

/* ───────────────────────── 7. Sanitization Pipe (TrimStringsPipe) ───────────────────────── */

// TrimStringsPipe trims leading/trailing whitespace from all exported string fields
// on incoming DTO structs before validation runs.
func TrimStringsPipe() Pipe {
	return PipeFunc(func(_ *Ctx, value any) (any, error) {
		if value == nil {
			return nil, nil
		}
		rv := reflect.ValueOf(value)
		if rv.Kind() == reflect.Struct {
			cp := reflect.New(rv.Type())
			cp.Elem().Set(rv)
			trimStructStrings(cp.Elem())
			return cp.Elem().Interface(), nil
		}
		if rv.Kind() == reflect.Pointer && !rv.IsNil() && rv.Elem().Kind() == reflect.Struct {
			trimStructStrings(rv.Elem())
		}
		return value, nil
	})
}

func trimStructStrings(v reflect.Value) {
	rt := v.Type()
	for i := 0; i < rt.NumField(); i++ {
		if !rt.Field(i).IsExported() {
			continue
		}
		fv := v.Field(i)
		switch fv.Kind() {
		case reflect.String:
			fv.SetString(strings.TrimSpace(fv.String()))
		case reflect.Struct:
			trimStructStrings(fv)
		}
	}
}
