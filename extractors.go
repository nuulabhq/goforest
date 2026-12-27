package forest

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

/* ───────────────────────── Request Extractor Contracts ───────────────────────── */

// RequestExtractor is implemented by reusable input types that bind themselves
// from [*Ctx] during typed handler extraction (for example tenant headers,
// pagination structs, auth principals, or custom body decoders).
// Implement ExtractRequest on a pointer receiver so the bound value is populated in place.
type RequestExtractor interface {
	ExtractRequest(ctx *Ctx) error
}

// BodyExtractor marks a [RequestExtractor] that consumes the HTTP request body.
// At most one body consumer is permitted per request type: a request struct
// cannot combine multiple BodyExtractors or mix a BodyExtractor with implicit
// struct-level JSON body fields.
type BodyExtractor interface {
	RequestExtractor
	ConsumesBody() bool
}

var (
	requestExtractorType       = reflect.TypeFor[RequestExtractor]()
	bodyExtractorType          = reflect.TypeFor[BodyExtractor]()
	openAPIRequestDescriberTyp = reflect.TypeFor[OpenAPIRequestDescriber]()
	textUnmarshalerType        = reflect.TypeFor[encoding.TextUnmarshaler]()
	multipartFileType          = reflect.TypeFor[MultipartFile]()
	uploadedFileType           = reflect.TypeFor[UploadedFile]()
)

type contractValidator interface {
	validateContract() error
}

var contractValidatorType = reflect.TypeFor[contractValidator]()

/* ───────────────────────── Per-Request Resource Cleanup ───────────────────────── */

const requestCleanupLocalKey = "__forest_request_cleanups"

type requestCleanups struct {
	mu  sync.Mutex
	fns []func()
}

func registerRequestCleanup(ctx *Ctx, fn func()) {
	if ctx == nil || fn == nil {
		return
	}
	list := GetOrSet(ctx, requestCleanupLocalKey, func() *requestCleanups {
		return &requestCleanups{}
	})
	list.mu.Lock()
	list.fns = append(list.fns, fn)
	list.mu.Unlock()
}

func runRequestCleanups(ctx *Ctx) {
	if ctx == nil {
		return
	}
	list, ok := GetAs[*requestCleanups](ctx, requestCleanupLocalKey)
	if !ok || list == nil {
		return
	}
	list.mu.Lock()
	fns := list.fns
	list.fns = nil
	list.mu.Unlock()
	for i := len(fns) - 1; i >= 0; i-- {
		fns[i]()
	}
}

/* ───────────────────────── Per-Field & Whole-Body Limits ───────────────────────── */

const (
	defaultFormMaxBodyBytes      int64 = 1 << 20  // 1 MiB
	defaultFormMaxFields         int   = 128      // total key/value entries
	defaultFieldMaxBytes         int64 = 64 << 10 // 64 KiB per text/JSON field
	defaultMultipartMaxBodyBytes int64 = 32 << 20 // 32 MiB total request
	defaultMultipartMaxMemory    int64 = 1 << 20  // 1 MiB in-memory threshold per file
	defaultMultipartMaxParts     int   = 64       // total multipart parts
	defaultMultipartMaxFileBytes int64 = 10 << 20 // 10 MiB per file
)

// FieldLimit configures binding limits for a single form or multipart field.
// It can be declared via the `limit:"..."` struct tag or programmatically via
// [FormConfigurer] / [MultipartConfigurer].
type FieldLimit struct {
	MaxBytes    int64    // maximum bytes per value or per file
	MaxCount    int      // maximum occurrences (values or files) for this field
	AllowedMIME []string // allowed MIME types (file parts; supports wildcards like image/*)
	AllowedExts []string // allowed file extensions (case-insensitive, with leading dot)
	SniffMIME   bool     // sniff first 512 bytes with http.DetectContentType
}

// FormLimits configures whole-request and per-field limits for [Form].
type FormLimits struct {
	MaxBodyBytes  int64                 // total URL-encoded request body cap (default 1 MiB)
	MaxFields     int                   // maximum total form key/value entries (default 128)
	MaxFieldBytes int64                 // default per-value byte cap (default 64 KiB)
	RejectUnknown bool                  // return 400 when unexpected form keys are sent
	Fields        map[string]FieldLimit // per-field overrides keyed by form field name
}

// FormConfigurer can be implemented by the target struct T in [Form] to
// customize whole-form and per-field limits in Go code.
type FormConfigurer interface {
	FormLimits() FormLimits
}

// MultipartLimits configures whole-request and per-field limits for [Multipart].
type MultipartLimits struct {
	MaxBodyBytes   int64                 // total multipart request body cap (default 32 MiB)
	MaxMemoryBytes int64                 // per-file in-memory threshold before spilling to temp file (default 1 MiB)
	MaxParts       int                   // maximum total multipart parts (default 64)
	MaxFieldBytes  int64                 // default per-text/JSON-field byte cap (default 64 KiB)
	MaxFileBytes   int64                 // default per-file byte cap (default 10 MiB)
	RejectUnknown  bool                  // return 400 when unexpected multipart fields are sent
	Fields         map[string]FieldLimit // per-field overrides keyed by form field name
}

// MultipartConfigurer can be implemented by the target struct T in [Multipart] to
// customize whole-request and per-field limits in Go code.
type MultipartConfigurer interface {
	MultipartLimits() MultipartLimits
}

var (
	formConfigurerType      = reflect.TypeFor[FormConfigurer]()
	multipartConfigurerType = reflect.TypeFor[MultipartConfigurer]()
)

/* ───────────────────────── MultipartFile ───────────────────────── */

// MultipartFile represents an uploaded file bound by [Multipart].
// Files up to MultipartLimits.MaxMemoryBytes remain in memory; larger files
// spill to a temporary file that is automatically removed when the handler returns.
type MultipartFile struct {
	Field       string
	Filename    string
	Size        int64
	ContentType string
	Header      textproto.MIMEHeader

	data    []byte
	tmpPath string
	mu      sync.Mutex
	closed  bool
}

// InMemory reports whether the uploaded file bytes are held in memory rather
// than spilled to a temporary file on disk.
func (f *MultipartFile) InMemory() bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tmpPath == ""
}

// Open returns an io.ReadCloser for reading the uploaded file contents.
func (f *MultipartFile) Open() (io.ReadCloser, error) {
	if f == nil {
		return nil, BadRequest("uploaded file is nil")
	}
	f.mu.Lock()
	closed := f.closed
	tmpPath := f.tmpPath
	data := f.data
	f.mu.Unlock()
	if closed {
		return nil, errors.New("forest: multipart file already closed")
	}
	if tmpPath != "" {
		return os.Open(tmpPath)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// Bytes reads and returns the full contents of the uploaded file.
func (f *MultipartFile) Bytes() ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// SaveTo writes the uploaded file into dir using its sanitized base filename.
func (f *MultipartFile) SaveTo(dir string) (string, error) {
	if f == nil {
		return "", BadRequest("uploaded file is nil")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	safeName := filepath.Base(f.Filename)
	if safeName == "" || safeName == "." || safeName == ".." {
		return "", BadRequest("invalid upload filename")
	}
	dstPath := filepath.Join(dir, safeName)
	src, err := f.Open()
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

// Close releases any temporary file allocated for this upload. It is safe to
// call multiple times and is automatically called when a typed handler returns.
func (f *MultipartFile) Close() error {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return nil
	}
	f.closed = true
	tmpPath := f.tmpPath
	f.tmpPath = ""
	f.data = nil
	f.mu.Unlock()
	if tmpPath != "" {
		if err := os.Remove(tmpPath); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

/* ───────────────────────── Bounded Body Reader ───────────────────────── */

var errBodyLimitExceeded = errors.New("forest: request body exceeds limit")

type boundedBodyReader struct {
	r         io.Reader
	remaining int64
	bounded   bool
	exceeded  bool
}

func newBoundedBodyReader(r io.Reader, maxBytes int64) *boundedBodyReader {
	return &boundedBodyReader{
		r:         r,
		remaining: maxBytes,
		bounded:   maxBytes > 0,
	}
}

func (b *boundedBodyReader) Read(p []byte) (int, error) {
	if b.exceeded {
		return 0, errBodyLimitExceeded
	}
	if b.bounded {
		if b.remaining <= 0 {
			var probe [1]byte
			n, err := b.r.Read(probe[:])
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				b.exceeded = true
				return 0, errBodyLimitExceeded
			}
			if n > 0 {
				b.exceeded = true
				return 0, errBodyLimitExceeded
			}
			if err != nil {
				return 0, err
			}
			return 0, io.EOF
		}
		if int64(len(p)) > b.remaining {
			p = p[:b.remaining]
		}
	}
	n, err := b.r.Read(p)
	if b.bounded {
		b.remaining -= int64(n)
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		b.exceeded = true
		return n, errBodyLimitExceeded
	}
	return n, err
}

func isBodyTooLarge(err error, br *boundedBodyReader) bool {
	if br != nil && br.exceeded {
		return true
	}
	if errors.Is(err, errBodyLimitExceeded) {
		return true
	}
	var maxErr *http.MaxBytesError
	return errors.As(err, &maxErr)
}

func payloadTooLargeError() *HTTPError {
	return NewHTTPError(http.StatusRequestEntityTooLarge, "payload_too_large", "request body too large")
}

func unsupportedMediaTypeError(expected, got string) *HTTPError {
	if got == "" {
		return NewHTTPError(http.StatusUnsupportedMediaType, "unsupported_media_type", fmt.Sprintf("expected Content-Type %s", expected))
	}
	return NewHTTPError(http.StatusUnsupportedMediaType, "unsupported_media_type", fmt.Sprintf("expected Content-Type %s, got %s", expected, got))
}

func fieldLimitError(field, rule, message string) *HTTPError {
	return UnprocessableEntity("%s", message).WithDetails(ValidationErrors{
		{Field: field, Rule: rule, Message: message},
	})
}

/* ───────────────────────── Form / Multipart Struct Plan ───────────────────────── */

type formFieldKind uint8

const (
	formFieldScalar formFieldKind = iota
	formFieldSlice
	formFieldJSON
	formFieldMultipartFile
	formFieldMultipartFileSlice
	formFieldUploadedFile
	formFieldUploadedFileSlice
)

type formFieldPlan struct {
	index       []int
	goName      string
	name        string
	kind        formFieldKind
	preset      string
	limit       FieldLimit
	structField reflect.StructField
}

type formStructPlan struct {
	fields           []formFieldPlan
	byName           map[string]*formFieldPlan
	hasUploadedFiles bool
	goToFormName     map[string]string
}

var formStructPlans sync.Map // reflect.Type -> *formStructPlan

func formPlanFor(rt reflect.Type) *formStructPlan {
	rt = derefType(rt)
	if p, ok := formStructPlans.Load(rt); ok {
		return p.(*formStructPlan)
	}
	if rt == nil || rt.Kind() != reflect.Struct {
		panic(fmt.Sprintf("forest: form/multipart target type %v must be a struct", rt))
	}
	plan := &formStructPlan{
		byName:       make(map[string]*formFieldPlan),
		goToFormName: make(map[string]string),
	}
	var walk func(t reflect.Type, prefix []int)
	walk = func(t reflect.Type, prefix []int) {
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			if !sf.IsExported() {
				continue
			}
			idx := append(append([]int(nil), prefix...), i)
			if sf.Anonymous && sf.Type.Kind() == reflect.Struct && sf.Tag.Get("form") == "" && sf.Type != timeType {
				walk(sf.Type, idx)
				continue
			}
			if sf.Tag.Get("path") != "" || sf.Tag.Get("query") != "" || sf.Tag.Get("header") != "" || sf.Tag.Get("cookie") != "" {
				continue
			}
			formTag := sf.Tag.Get("form")
			if formTag == "-" {
				continue
			}
			name, opts, _ := strings.Cut(formTag, ",")
			if name == "" {
				if jt := sf.Tag.Get("json"); jt != "" && jt != "-" {
					name, _, _ = strings.Cut(jt, ",")
				}
			}
			if name == "" {
				name = sf.Name
			}

			limit, err := parseLimitTag(sf.Tag.Get("limit"))
			if err != nil {
				panic(fmt.Sprintf("forest: invalid limit tag on %s.%s: %v", rt.Name(), sf.Name, err))
			}

			kind := classifyFormField(sf.Type, opts)
			if kind == formFieldUploadedFile || kind == formFieldUploadedFileSlice {
				plan.hasUploadedFiles = true
			}
			fp := formFieldPlan{
				index:       idx,
				goName:      sf.Name,
				name:        name,
				kind:        kind,
				preset:      sf.Tag.Get("default"),
				limit:       limit,
				structField: sf,
			}
			plan.fields = append(plan.fields, fp)
			display := fieldDisplayName(sf)
			if display != name {
				plan.goToFormName[display] = name
			}
		}
	}
	walk(rt, nil)
	for i := range plan.fields {
		f := &plan.fields[i]
		plan.byName[f.name] = f
	}
	actual, _ := formStructPlans.LoadOrStore(rt, plan)
	return actual.(*formStructPlan)
}

func classifyFormField(ft reflect.Type, formOpts string) formFieldKind {
	for _, opt := range strings.Split(formOpts, ",") {
		if strings.TrimSpace(opt) == "json" {
			return formFieldJSON
		}
	}
	if ft == reflect.PointerTo(multipartFileType) {
		return formFieldMultipartFile
	}
	if ft == reflect.SliceOf(reflect.PointerTo(multipartFileType)) {
		return formFieldMultipartFileSlice
	}
	if ft == reflect.PointerTo(uploadedFileType) {
		return formFieldUploadedFile
	}
	if ft == reflect.SliceOf(reflect.PointerTo(uploadedFileType)) {
		return formFieldUploadedFileSlice
	}
	if ft.Kind() == reflect.Slice && ft.Elem().Kind() != reflect.Uint8 {
		return formFieldSlice
	}
	return formFieldScalar
}

func parseLimitTag(raw string) (FieldLimit, error) {
	var lim FieldLimit
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return lim, nil
	}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, hasVal := strings.Cut(part, "=")
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		switch k {
		case "max_bytes", "max_size":
			if !hasVal || v == "" {
				return lim, fmt.Errorf("%s requires a byte size", k)
			}
			n, err := parseByteSize(v)
			if err != nil || n <= 0 {
				return lim, fmt.Errorf("invalid %s %q", k, v)
			}
			lim.MaxBytes = n
		case "max_count":
			if !hasVal || v == "" {
				return lim, errors.New("max_count requires a positive integer")
			}
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				return lim, fmt.Errorf("invalid max_count %q", v)
			}
			lim.MaxCount = n
		case "mime", "accept":
			if !hasVal || v == "" {
				return lim, fmt.Errorf("%s requires one or more MIME types", k)
			}
			lim.AllowedMIME = splitTagList(v)
		case "ext":
			if !hasVal || v == "" {
				return lim, errors.New("ext requires one or more extensions")
			}
			lim.AllowedExts = splitTagList(v)
		case "sniff":
			if !hasVal || v == "" {
				lim.SniffMIME = true
			} else {
				b, err := strconv.ParseBool(v)
				if err != nil {
					return lim, fmt.Errorf("invalid sniff %q", v)
				}
				lim.SniffMIME = b
			}
		default:
			return lim, fmt.Errorf("unknown directive %q", k)
		}
	}
	return lim, nil
}

func splitTagList(v string) []string {
	sep := "|"
	if !strings.Contains(v, "|") && strings.Contains(v, ";") {
		sep = ";"
	}
	parts := strings.Split(v, sep)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func parseByteSize(s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty byte size")
	}
	upper := strings.ToUpper(s)
	type suffix struct {
		unit string
		mult int64
	}
	suffixes := []suffix{
		{"GIB", 1 << 30},
		{"GB", 1 << 30},
		{"MIB", 1 << 20},
		{"MB", 1 << 20},
		{"KIB", 1 << 10},
		{"KB", 1 << 10},
		{"B", 1},
	}
	for _, suf := range suffixes {
		if strings.HasSuffix(upper, suf.unit) {
			numStr := strings.TrimSpace(s[:len(s)-len(suf.unit)])
			n, err := strconv.ParseInt(numStr, 10, 64)
			if err != nil {
				return 0, err
			}
			return n * suf.mult, nil
		}
	}
	return strconv.ParseInt(s, 10, 64)
}

func mergeFieldLimit(tagLimit FieldLimit, override FieldLimit, hasOverride bool) FieldLimit {
	out := tagLimit
	if !hasOverride {
		return out
	}
	if override.MaxBytes > 0 {
		out.MaxBytes = override.MaxBytes
	}
	if override.MaxCount > 0 {
		out.MaxCount = override.MaxCount
	}
	if len(override.AllowedMIME) > 0 {
		out.AllowedMIME = override.AllowedMIME
	}
	if len(override.AllowedExts) > 0 {
		out.AllowedExts = override.AllowedExts
	}
	if override.SniffMIME {
		out.SniffMIME = true
	}
	return out
}

func validateFormStructValue(v any, plan *formStructPlan) error {
	err := Validate(v)
	if err == nil {
		return nil
	}
	ve, ok := err.(ValidationErrors)
	if !ok || len(plan.goToFormName) == 0 {
		return err
	}
	remapped := make(ValidationErrors, len(ve))
	for i, fe := range ve {
		remapped[i] = remapFieldError(fe, plan.goToFormName)
	}
	return remapped
}

func remapFieldError(fe FieldError, mapping map[string]string) FieldError {
	head, tail, hasTail := strings.Cut(fe.Field, ".")
	base, bracket, hasBracket := strings.Cut(head, "[")
	if mapped, ok := mapping[base]; ok {
		newHead := mapped
		if hasBracket {
			newHead += "[" + bracket
		}
		newField := newHead
		if hasTail {
			newField += "." + tail
		}
		oldField := fe.Field
		fe.Field = newField
		if strings.HasPrefix(fe.Message, oldField+" ") {
			fe.Message = newField + fe.Message[len(oldField):]
		}
	}
	return fe
}

/* ───────────────────────── Form[T] Extractor ───────────────────────── */

// Form extracts and validates an application/x-www-form-urlencoded request body
// into Value. It can be used as a top-level handler input or composed as a field
// in a larger request struct alongside path, query, header, cookie, or custom
// non-body extractors.
//
// Fields on T use `form:"name"` tags (falling back to json tag or field name),
// optional `default:"..."` values, `validate:"..."` rules, and `limit:"..."`
// per-field caps. Implement [FormConfigurer] on T to customize whole-form limits.
type Form[T any] struct {
	Value T
}

func (Form[T]) ConsumesBody() bool { return true }

func (f *Form[T]) validateContract() error {
	plan := formPlanFor(TypeOf[T]())
	return validateFormStructValue(&f.Value, plan)
}

func (f *Form[T]) ExtractRequest(ctx *Ctx) error {
	ct := ctx.Header("Content-Type")
	mediaType, _, err := mime.ParseMediaType(ct)
	if err != nil || !strings.EqualFold(mediaType, "application/x-www-form-urlencoded") {
		return unsupportedMediaTypeError("application/x-www-form-urlencoded", ct)
	}

	plan := formPlanFor(TypeOf[T]())
	limits := normalizeFormLimits(formLimitsForType(TypeOf[T]()))

	req := ctx.Request()
	elem := reflect.ValueOf(&f.Value).Elem()
	if elem.Kind() == reflect.Pointer {
		if elem.IsNil() {
			elem.Set(reflect.New(elem.Type().Elem()))
		}
		elem = elem.Elem()
	}
	if req == nil || req.Body == nil {
		return applyFormDefaults(elem, plan, nil)
	}
	if limits.MaxBodyBytes > 0 && req.ContentLength > limits.MaxBodyBytes {
		return payloadTooLargeError()
	}
	br := newBoundedBodyReader(req.Body, limits.MaxBodyBytes)
	raw, err := io.ReadAll(br)
	if err != nil {
		if isBodyTooLarge(err, br) {
			return payloadTooLargeError()
		}
		return BadRequest("cannot read form body: %v", err)
	}

	values, err := url.ParseQuery(string(raw))
	if err != nil {
		return BadRequest("invalid form body: %v", err)
	}

	totalEntries := 0
	for key, vals := range values {
		totalEntries += len(vals)
		if limits.MaxFields > 0 && totalEntries > limits.MaxFields {
			return fieldLimitError(key, "max_fields", fmt.Sprintf("form exceeds maximum field count %d", limits.MaxFields))
		}
		if limits.RejectUnknown && plan.byName[key] == nil {
			return BadRequest("unknown form field %q", key)
		}
	}

	seen := make(map[string]bool, len(values))
	for i := range plan.fields {
		fp := &plan.fields[i]
		vals, ok := values[fp.name]
		if !ok {
			continue
		}
		seen[fp.name] = true
		override, hasOverride := limits.Fields[fp.name]
		fl := mergeFieldLimit(fp.limit, override, hasOverride)
		maxBytes := fl.MaxBytes
		if maxBytes <= 0 {
			maxBytes = limits.MaxFieldBytes
		}
		if fp.kind != formFieldSlice {
			fl.MaxCount = 1
		}
		if fl.MaxCount > 0 && len(vals) > fl.MaxCount {
			return fieldLimitError(fp.name, "max_count", fmt.Sprintf("form field %q exceeds max count %d", fp.name, fl.MaxCount))
		}
		for _, v := range vals {
			if maxBytes > 0 && int64(len(v)) > maxBytes {
				return fieldLimitError(fp.name, "max_bytes", fmt.Sprintf("form field %q exceeds max size %d bytes", fp.name, maxBytes))
			}
		}
		fv := fieldByIndexAlloc(elem, fp.index)
		if err := setFormValues(fv, fp, vals); err != nil {
			return BadRequest("invalid form field %s: %v", fp.name, err)
		}
	}
	return applyFormDefaults(elem, plan, seen)
}

func (Form[T]) OpenAPIRequest(b *OpenAPISchemaBuilder) OpenAPIRequestSpec {
	t := TypeOf[T]()
	limits := normalizeFormLimits(formLimitsForType(t))
	schema := buildFormSchema(t, b.schemas, false, limits.Fields, nil)
	mt := OpenAPIMediaType{Schema: schema}
	if ex, ok := exampleFromType(t); ok {
		mt.Example = ex
	}
	return OpenAPIRequestSpec{
		RequestBody: &OpenAPIRequestBody{
			Required: true,
			Content: map[string]OpenAPIMediaType{
				"application/x-www-form-urlencoded": mt,
			},
		},
	}
}

func formLimitsForType(t reflect.Type) FormLimits {
	base := derefType(t)
	if base == nil {
		return FormLimits{}
	}
	if base.Implements(formConfigurerType) {
		return reflect.Zero(base).Interface().(FormConfigurer).FormLimits()
	}
	if reflect.PointerTo(base).Implements(formConfigurerType) {
		return reflect.New(base).Interface().(FormConfigurer).FormLimits()
	}
	return FormLimits{}
}

func normalizeFormLimits(cfg FormLimits) FormLimits {
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = defaultFormMaxBodyBytes
	}
	if cfg.MaxFields <= 0 {
		cfg.MaxFields = defaultFormMaxFields
	}
	if cfg.MaxFieldBytes <= 0 {
		cfg.MaxFieldBytes = defaultFieldMaxBytes
	}
	return cfg
}

/* ───────────────────────── Multipart[T] Extractor ───────────────────────── */

// Multipart extracts and validates a multipart/form-data request body (including
// text fields, JSON metadata parts tagged `form:"meta,json"`, and file parts
// typed as [*MultipartFile], [[]*MultipartFile], [*UploadedFile], or
// [[]*UploadedFile]) into Value.
//
// Per-field limits can be declared with `limit:"max_bytes=...,max_count=...,mime=...,ext=...,sniff"`
// or via [MultipartConfigurer] on T. Spilled temporary files are automatically
// cleaned up when the handler returns.
type Multipart[T any] struct {
	Value   T
	cleanup func()
}

// Close releases any temporary files allocated during multipart extraction.
// Typed handlers ([Handle], [HandleVoid]) call this automatically on return;
// manual handlers calling ExtractRequest directly can defer m.Close().
func (m *Multipart[T]) Close() error {
	if m != nil && m.cleanup != nil {
		fn := m.cleanup
		m.cleanup = nil
		fn()
	}
	return nil
}

func (Multipart[T]) ConsumesBody() bool { return true }

func (m *Multipart[T]) validateContract() error {
	plan := formPlanFor(TypeOf[T]())
	return validateFormStructValue(&m.Value, plan)
}

func (m *Multipart[T]) ExtractRequest(ctx *Ctx) error {
	ct := ctx.Header("Content-Type")
	mediaType, params, err := mime.ParseMediaType(ct)
	if err != nil || !strings.EqualFold(mediaType, "multipart/form-data") {
		return unsupportedMediaTypeError("multipart/form-data", ct)
	}
	boundary := params["boundary"]
	if boundary == "" {
		return BadRequest("missing multipart boundary")
	}

	t := TypeOf[T]()
	plan := formPlanFor(t)
	limits := normalizeMultipartLimits(multipartLimitsForType(t))

	req := ctx.Request()
	if req == nil || req.Body == nil {
		return BadRequest("request body is empty")
	}
	if limits.MaxBodyBytes > 0 && req.ContentLength > limits.MaxBodyBytes {
		return payloadTooLargeError()
	}
	br := newBoundedBodyReader(req.Body, limits.MaxBodyBytes)
	mr := multipart.NewReader(br, boundary)

	if plan.hasUploadedFiles {
		return m.extractWithUploadedFiles(ctx, mr, br, plan, limits)
	}
	return m.extractStreaming(ctx, mr, br, plan, limits)
}

func (m *Multipart[T]) extractStreaming(
	ctx *Ctx,
	mr *multipart.Reader,
	br *boundedBodyReader,
	plan *formStructPlan,
	limits MultipartLimits,
) error {
	elem := reflect.ValueOf(&m.Value).Elem()
	if elem.Kind() == reflect.Pointer {
		if elem.IsNil() {
			elem.Set(reflect.New(elem.Type().Elem()))
		}
		elem = elem.Elem()
	}
	counts := make(map[string]int, len(plan.fields))
	seen := make(map[string]bool, len(plan.fields))
	var createdFiles []*MultipartFile
	cleanupAll := func() {
		for _, f := range createdFiles {
			_ = f.Close()
		}
	}
	succeeded := false
	defer func() {
		if !succeeded {
			cleanupAll()
		}
	}()

	totalParts := 0
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			if isBodyTooLarge(err, br) {
				return payloadTooLargeError()
			}
			return BadRequest("invalid multipart body: %v", err)
		}
		totalParts++
		if limits.MaxParts > 0 && totalParts > limits.MaxParts {
			_ = part.Close()
			return fieldLimitError(part.FormName(), "max_parts", fmt.Sprintf("multipart request exceeds max part count %d", limits.MaxParts))
		}

		name := part.FormName()
		fp := plan.byName[name]
		if fp == nil {
			if limits.RejectUnknown {
				_ = part.Close()
				return BadRequest("unknown multipart field %q", name)
			}
			if _, err := io.Copy(io.Discard, part); err != nil {
				_ = part.Close()
				if isBodyTooLarge(err, br) {
					return payloadTooLargeError()
				}
				return BadRequest("invalid multipart part %q: %v", name, err)
			}
			_ = part.Close()
			continue
		}

		seen[name] = true
		counts[name]++
		override, hasOverride := limits.Fields[name]
		fl := mergeFieldLimit(fp.limit, override, hasOverride)

		switch fp.kind {
		case formFieldMultipartFile, formFieldMultipartFileSlice:
			if part.FileName() == "" {
				_ = part.Close()
				return BadRequest("multipart field %q must be a file upload", name)
			}
			maxCount := fl.MaxCount
			if maxCount == 0 && fp.kind == formFieldMultipartFile {
				maxCount = 1
			}
			if maxCount > 0 && counts[name] > maxCount {
				_ = part.Close()
				return fieldLimitError(name, "max_count", fmt.Sprintf("field %q exceeds max file count %d", name, maxCount))
			}
			if len(fl.AllowedExts) > 0 && !matchAnyExt(part.FileName(), fl.AllowedExts) {
				ext := strings.ToLower(filepath.Ext(part.FileName()))
				_ = part.Close()
				return fieldLimitError(name, "ext", fmt.Sprintf("file %q has disallowed extension %q", part.FileName(), ext))
			}
			maxBytes := fl.MaxBytes
			if maxBytes <= 0 {
				maxBytes = limits.MaxFileBytes
			}
			mf, err := readMultipartFilePart(part, name, maxBytes, limits.MaxMemoryBytes, fl, br)
			_ = part.Close()
			if err != nil {
				return err
			}
			createdFiles = append(createdFiles, mf)
			fv := fieldByIndexAlloc(elem, fp.index)
			if fp.kind == formFieldMultipartFile {
				fv.Set(reflect.ValueOf(mf))
			} else {
				fv.Set(reflect.Append(fv, reflect.ValueOf(mf)))
			}

		case formFieldJSON:
			maxCount := fl.MaxCount
			if maxCount == 0 {
				maxCount = 1
			}
			if counts[name] > maxCount {
				_ = part.Close()
				return fieldLimitError(name, "max_count", fmt.Sprintf("field %q exceeds max count %d", name, maxCount))
			}
			maxBytes := fl.MaxBytes
			if maxBytes <= 0 {
				maxBytes = limits.MaxFieldBytes
			}
			raw, err := readLimitedPart(part, name, maxBytes, br)
			_ = part.Close()
			if err != nil {
				return err
			}
			trimmed := bytes.TrimSpace(raw)
			if len(trimmed) == 0 {
				return BadRequest("multipart JSON field %q is empty", name)
			}
			fv := fieldByIndexAlloc(elem, fp.index)
			if err := json.Unmarshal(trimmed, fv.Addr().Interface()); err != nil {
				return BadRequest("invalid JSON in multipart field %s: %v", name, err)
			}

		default:
			if fp.kind != formFieldSlice {
				fl.MaxCount = 1
			}
			if fl.MaxCount > 0 && counts[name] > fl.MaxCount {
				_ = part.Close()
				return fieldLimitError(name, "max_count", fmt.Sprintf("field %q exceeds max count %d", name, fl.MaxCount))
			}
			maxBytes := fl.MaxBytes
			if maxBytes <= 0 {
				maxBytes = limits.MaxFieldBytes
			}
			raw, err := readLimitedPart(part, name, maxBytes, br)
			_ = part.Close()
			if err != nil {
				return err
			}
			fv := fieldByIndexAlloc(elem, fp.index)
			if fp.kind == formFieldSlice {
				if err := appendFieldFromString(fv, string(raw)); err != nil {
					return BadRequest("invalid multipart field %s: %v", name, err)
				}
			} else {
				if err := setExtendedFieldFromString(fv, string(raw)); err != nil {
					return BadRequest("invalid multipart field %s: %v", name, err)
				}
			}
		}
	}

	if err := applyFormDefaults(elem, plan, seen); err != nil {
		return err
	}
	if len(createdFiles) > 0 {
		m.cleanup = cleanupAll
		registerRequestCleanup(ctx, func() { _ = m.Close() })
	}
	succeeded = true
	return nil
}

func (m *Multipart[T]) extractWithUploadedFiles(
	ctx *Ctx,
	mr *multipart.Reader,
	br *boundedBodyReader,
	plan *formStructPlan,
	limits MultipartLimits,
) error {
	form, err := mr.ReadForm(limits.MaxMemoryBytes)
	if err != nil {
		if isBodyTooLarge(err, br) {
			return payloadTooLargeError()
		}
		return BadRequest("invalid multipart form: %v", err)
	}
	succeeded := false
	defer func() {
		if !succeeded {
			_ = form.RemoveAll()
		}
	}()

	totalParts := 0
	for key, vals := range form.Value {
		totalParts += len(vals)
		if limits.RejectUnknown && plan.byName[key] == nil {
			return BadRequest("unknown multipart field %q", key)
		}
	}
	for key, fhs := range form.File {
		totalParts += len(fhs)
		if limits.RejectUnknown && plan.byName[key] == nil {
			return BadRequest("unknown multipart field %q", key)
		}
	}
	if limits.MaxParts > 0 && totalParts > limits.MaxParts {
		return fieldLimitError("_", "max_parts", fmt.Sprintf("multipart request exceeds max part count %d", limits.MaxParts))
	}

	elem := reflect.ValueOf(&m.Value).Elem()
	if elem.Kind() == reflect.Pointer {
		if elem.IsNil() {
			elem.Set(reflect.New(elem.Type().Elem()))
		}
		elem = elem.Elem()
	}
	seen := make(map[string]bool, len(plan.fields))
	for i := range plan.fields {
		fp := &plan.fields[i]
		override, hasOverride := limits.Fields[fp.name]
		fl := mergeFieldLimit(fp.limit, override, hasOverride)

		switch fp.kind {
		case formFieldUploadedFile, formFieldUploadedFileSlice:
			fhs := form.File[fp.name]
			if len(fhs) == 0 {
				continue
			}
			seen[fp.name] = true
			maxCount := fl.MaxCount
			if maxCount == 0 && fp.kind == formFieldUploadedFile {
				maxCount = 1
			}
			maxBytes := fl.MaxBytes
			if maxBytes <= 0 {
				maxBytes = limits.MaxFileBytes
			}
			cfg := FileUploadConfig{
				MaxSize:     maxBytes,
				MaxCount:    maxCount,
				AllowedMIME: fl.AllowedMIME,
				AllowedExts: fl.AllowedExts,
				SniffMIME:   fl.SniffMIME,
			}
			validated, err := validateUploadedFileHeaders(fp.name, fhs, cfg)
			if err != nil {
				return err
			}
			fv := fieldByIndexAlloc(elem, fp.index)
			if fp.kind == formFieldUploadedFile {
				fv.Set(reflect.ValueOf(validated[0]))
			} else {
				fv.Set(reflect.ValueOf(validated))
			}

		case formFieldMultipartFile, formFieldMultipartFileSlice:
			fhs := form.File[fp.name]
			if len(fhs) == 0 {
				continue
			}
			seen[fp.name] = true
			maxCount := fl.MaxCount
			if maxCount == 0 && fp.kind == formFieldMultipartFile {
				maxCount = 1
			}
			maxBytes := fl.MaxBytes
			if maxBytes <= 0 {
				maxBytes = limits.MaxFileBytes
			}
			cfg := FileUploadConfig{
				MaxSize:     maxBytes,
				MaxCount:    maxCount,
				AllowedMIME: fl.AllowedMIME,
				AllowedExts: fl.AllowedExts,
				SniffMIME:   fl.SniffMIME,
			}
			validated, err := validateUploadedFileHeaders(fp.name, fhs, cfg)
			if err != nil {
				return err
			}
			fv := fieldByIndexAlloc(elem, fp.index)
			for _, uf := range validated {
				data, err := uf.Bytes()
				if err != nil {
					return BadRequest("cannot read uploaded file %q: %v", uf.Filename, err)
				}
				mf := &MultipartFile{
					Field:       uf.Field,
					Filename:    uf.Filename,
					Size:        uf.Size,
					ContentType: uf.ContentType,
					Header:      uf.Header.Header,
					data:        data,
				}
				if fp.kind == formFieldMultipartFile {
					fv.Set(reflect.ValueOf(mf))
				} else {
					fv.Set(reflect.Append(fv, reflect.ValueOf(mf)))
				}
			}

		case formFieldJSON:
			vals := form.Value[fp.name]
			if len(vals) == 0 {
				continue
			}
			seen[fp.name] = true
			maxCount := fl.MaxCount
			if maxCount == 0 {
				maxCount = 1
			}
			if len(vals) > maxCount {
				return fieldLimitError(fp.name, "max_count", fmt.Sprintf("field %q exceeds max count %d", fp.name, maxCount))
			}
			maxBytes := fl.MaxBytes
			if maxBytes <= 0 {
				maxBytes = limits.MaxFieldBytes
			}
			if maxBytes > 0 && int64(len(vals[0])) > maxBytes {
				return fieldLimitError(fp.name, "max_bytes", fmt.Sprintf("field %q exceeds max size %d bytes", fp.name, maxBytes))
			}
			fv := fieldByIndexAlloc(elem, fp.index)
			if err := json.Unmarshal([]byte(vals[0]), fv.Addr().Interface()); err != nil {
				return BadRequest("invalid JSON in multipart field %s: %v", fp.name, err)
			}

		default:
			vals := form.Value[fp.name]
			if len(vals) == 0 {
				continue
			}
			seen[fp.name] = true
			if fp.kind != formFieldSlice {
				fl.MaxCount = 1
			}
			if fl.MaxCount > 0 && len(vals) > fl.MaxCount {
				return fieldLimitError(fp.name, "max_count", fmt.Sprintf("field %q exceeds max count %d", fp.name, fl.MaxCount))
			}
			maxBytes := fl.MaxBytes
			if maxBytes <= 0 {
				maxBytes = limits.MaxFieldBytes
			}
			for _, v := range vals {
				if maxBytes > 0 && int64(len(v)) > maxBytes {
					return fieldLimitError(fp.name, "max_bytes", fmt.Sprintf("field %q exceeds max size %d bytes", fp.name, maxBytes))
				}
			}
			fv := fieldByIndexAlloc(elem, fp.index)
			if err := setFormValues(fv, fp, vals); err != nil {
				return BadRequest("invalid multipart field %s: %v", fp.name, err)
			}
		}
	}

	if err := applyFormDefaults(elem, plan, seen); err != nil {
		return err
	}
	m.cleanup = func() { _ = form.RemoveAll() }
	registerRequestCleanup(ctx, func() { _ = m.Close() })
	succeeded = true
	return nil
}

func validateUploadedFileHeaders(field string, fhs []*multipart.FileHeader, opt FileUploadConfig) ([]*UploadedFile, error) {
	if opt.MaxCount > 0 && len(fhs) > opt.MaxCount {
		return nil, fieldLimitError(field, "max_count", fmt.Sprintf("field %q exceeds max file count %d", field, opt.MaxCount))
	}
	out := make([]*UploadedFile, 0, len(fhs))
	for _, fh := range fhs {
		if opt.MaxSize > 0 && fh.Size > opt.MaxSize {
			return nil, fieldLimitError(field, "max_bytes", fmt.Sprintf("file %q exceeds max size %d bytes", fh.Filename, opt.MaxSize))
		}
		if len(opt.AllowedExts) > 0 && !matchAnyExt(fh.Filename, opt.AllowedExts) {
			ext := strings.ToLower(filepath.Ext(fh.Filename))
			return nil, fieldLimitError(field, "ext", fmt.Sprintf("file %q has disallowed extension %q", fh.Filename, ext))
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
			return nil, fieldLimitError(field, "mime", fmt.Sprintf("file %q has disallowed content type %q", fh.Filename, ct))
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

func readLimitedPart(part *multipart.Part, field string, maxBytes int64, br *boundedBodyReader) ([]byte, error) {
	var r io.Reader = part
	if maxBytes > 0 {
		r = io.LimitReader(part, maxBytes+1)
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		if isBodyTooLarge(err, br) {
			return nil, payloadTooLargeError()
		}
		return nil, BadRequest("cannot read multipart field %q: %v", field, err)
	}
	if maxBytes > 0 && int64(len(raw)) > maxBytes {
		return nil, fieldLimitError(field, "max_bytes", fmt.Sprintf("field %q exceeds max size %d bytes", field, maxBytes))
	}
	return raw, nil
}

func readMultipartFilePart(
	part *multipart.Part,
	field string,
	maxBytes int64,
	maxMem int64,
	fl FieldLimit,
	br *boundedBodyReader,
) (*MultipartFile, error) {
	var (
		memBuf   bytes.Buffer
		tmpFile  *os.File
		tmpPath  string
		sniffBuf [512]byte
		sniffLen int
		total    int64
	)
	cleanupTmp := func() {
		if tmpFile != nil {
			_ = tmpFile.Close()
			tmpFile = nil
		}
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
			tmpPath = ""
		}
	}

	buf := make([]byte, 32<<10)
	for {
		n, readErr := part.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			total += int64(n)
			if maxBytes > 0 && total > maxBytes {
				cleanupTmp()
				return nil, fieldLimitError(field, "max_bytes", fmt.Sprintf("file %q exceeds max size %d bytes", part.FileName(), maxBytes))
			}
			if sniffLen < len(sniffBuf) {
				copied := copy(sniffBuf[sniffLen:], chunk)
				sniffLen += copied
			}
			if tmpFile == nil && total > maxMem {
				f, err := os.CreateTemp("", "forest-upload-*")
				if err != nil {
					return nil, InternalServerError("failed to create upload temp file").WithCause(err)
				}
				tmpFile = f
				tmpPath = f.Name()
				if memBuf.Len() > 0 {
					if _, err := tmpFile.Write(memBuf.Bytes()); err != nil {
						cleanupTmp()
						return nil, InternalServerError("failed to buffer upload").WithCause(err)
					}
					memBuf.Reset()
				}
			}
			if tmpFile != nil {
				if _, err := tmpFile.Write(chunk); err != nil {
					cleanupTmp()
					return nil, InternalServerError("failed to write upload").WithCause(err)
				}
			} else {
				memBuf.Write(chunk)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			cleanupTmp()
			if isBodyTooLarge(readErr, br) {
				return nil, payloadTooLargeError()
			}
			return nil, BadRequest("cannot read uploaded file %q: %v", part.FileName(), readErr)
		}
	}

	if tmpFile != nil {
		if err := tmpFile.Close(); err != nil {
			cleanupTmp()
			return nil, InternalServerError("failed to finalize upload").WithCause(err)
		}
		tmpFile = nil
	}

	ct := part.Header.Get("Content-Type")
	if ct == "" || fl.SniffMIME {
		ct = http.DetectContentType(sniffBuf[:sniffLen])
	}
	if len(fl.AllowedMIME) > 0 && !matchAnyMIME(ct, fl.AllowedMIME) {
		cleanupTmp()
		return nil, fieldLimitError(field, "mime", fmt.Sprintf("file %q has disallowed content type %q", part.FileName(), ct))
	}

	hdr := make(textproto.MIMEHeader, len(part.Header))
	for k, v := range part.Header {
		hdr[k] = append([]string(nil), v...)
	}

	mf := &MultipartFile{
		Field:       field,
		Filename:    part.FileName(),
		Size:        total,
		ContentType: ct,
		Header:      hdr,
		tmpPath:     tmpPath,
	}
	if tmpPath == "" {
		mf.data = memBuf.Bytes()
	}
	return mf, nil
}

func matchAnyExt(filename string, allowed []string) bool {
	ext := strings.ToLower(filepath.Ext(filename))
	for _, a := range allowed {
		if strings.EqualFold(strings.TrimSpace(a), ext) {
			return true
		}
	}
	return false
}

func (Multipart[T]) OpenAPIRequest(b *OpenAPISchemaBuilder) OpenAPIRequestSpec {
	t := TypeOf[T]()
	limits := normalizeMultipartLimits(multipartLimitsForType(t))
	encoding := make(map[string]map[string]any)
	schema := buildFormSchema(t, b.schemas, true, limits.Fields, encoding)
	mt := OpenAPIMediaType{Schema: schema}
	if len(encoding) > 0 {
		mt.Encoding = encoding
	}
	if ex, ok := exampleFromType(t); ok {
		mt.Example = ex
	}
	return OpenAPIRequestSpec{
		RequestBody: &OpenAPIRequestBody{
			Required: true,
			Content: map[string]OpenAPIMediaType{
				"multipart/form-data": mt,
			},
		},
	}
}

func multipartLimitsForType(t reflect.Type) MultipartLimits {
	base := derefType(t)
	if base == nil {
		return MultipartLimits{}
	}
	if base.Implements(multipartConfigurerType) {
		return reflect.Zero(base).Interface().(MultipartConfigurer).MultipartLimits()
	}
	if reflect.PointerTo(base).Implements(multipartConfigurerType) {
		return reflect.New(base).Interface().(MultipartConfigurer).MultipartLimits()
	}
	return MultipartLimits{}
}

func normalizeMultipartLimits(cfg MultipartLimits) MultipartLimits {
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = defaultMultipartMaxBodyBytes
	}
	if cfg.MaxMemoryBytes <= 0 {
		cfg.MaxMemoryBytes = defaultMultipartMaxMemory
	}
	if cfg.MaxParts <= 0 {
		cfg.MaxParts = defaultMultipartMaxParts
	}
	if cfg.MaxFieldBytes <= 0 {
		cfg.MaxFieldBytes = defaultFieldMaxBytes
	}
	if cfg.MaxFileBytes <= 0 {
		cfg.MaxFileBytes = defaultMultipartMaxFileBytes
	}
	return cfg
}

/* ───────────────────────── JSONBody[T], TextBody, BytesBody ───────────────────────── */

// JSONBody extracts a single non-null JSON request body into Value.
// Use JSONBody inside a composed request struct when you want an explicit body
// consumer alongside custom extractors and parameter fields without mixing
// parameter tags into the domain DTO T.
type JSONBody[T any] struct {
	Value T
}

func (JSONBody[T]) ConsumesBody() bool { return true }

func (j *JSONBody[T]) validateContract() error {
	return Validate(&j.Value)
}

func (j *JSONBody[T]) ExtractRequest(ctx *Ctx) error {
	if ct := strings.TrimSpace(ctx.Header("Content-Type")); ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || (!strings.EqualFold(mediaType, "application/json") && !strings.HasSuffix(strings.ToLower(mediaType), "+json")) {
			return unsupportedMediaTypeError("application/json", ct)
		}
	}
	req := ctx.Request()
	if req.Body == nil || req.Body == http.NoBody {
		return BadRequest("request body is empty")
	}
	br := newBoundedBodyReader(req.Body, defaultFormMaxBodyBytes)
	raw, err := io.ReadAll(br)
	if isBodyTooLarge(err, br) {
		return payloadTooLargeError()
	}
	if err != nil {
		return BadRequest("cannot read JSON body").WithCause(err)
	}
	return decodeStrictJSONBytes(raw, &j.Value)
}

func (JSONBody[T]) OpenAPIRequest(b *OpenAPISchemaBuilder) OpenAPIRequestSpec {
	t := TypeOf[T]()
	mt := OpenAPIMediaType{Schema: b.SchemaFor(t)}
	if ex, ok := exampleFromType(t); ok {
		mt.Example = ex
	}
	return OpenAPIRequestSpec{
		RequestBody: &OpenAPIRequestBody{
			Required: true,
			Content: map[string]OpenAPIMediaType{
				"application/json": mt,
			},
		},
	}
}

// TextBody extracts a text/plain request body into Value (capped at 1 MiB unless
// a tighter [BodyLimit] middleware is applied).
type TextBody struct {
	Value       string
	ContentType string
}

func (TextBody) ConsumesBody() bool { return true }

func (t *TextBody) ExtractRequest(ctx *Ctx) error {
	ct := strings.TrimSpace(ctx.Header("Content-Type"))
	if ct != "" {
		mediaType, _, err := mime.ParseMediaType(ct)
		if err != nil || !strings.HasPrefix(strings.ToLower(mediaType), "text/") {
			return unsupportedMediaTypeError("text/plain", ct)
		}
		t.ContentType = mediaType
	} else {
		t.ContentType = "text/plain"
	}
	req := ctx.Request()
	if req == nil || req.Body == nil {
		return nil
	}
	br := newBoundedBodyReader(req.Body, defaultFormMaxBodyBytes)
	raw, err := io.ReadAll(br)
	if err != nil {
		if isBodyTooLarge(err, br) {
			return payloadTooLargeError()
		}
		return BadRequest("cannot read text body: %v", err)
	}
	t.Value = string(raw)
	return nil
}

func (TextBody) OpenAPIRequest(_ *OpenAPISchemaBuilder) OpenAPIRequestSpec {
	return OpenAPIRequestSpec{
		RequestBody: &OpenAPIRequestBody{
			Required: true,
			Content: map[string]OpenAPIMediaType{
				"text/plain": {Schema: map[string]any{"type": "string"}},
			},
		},
	}
}

// BytesBody extracts raw request body bytes (capped at 10 MiB unless a tighter
// [BodyLimit] middleware is applied) and documents application/octet-stream in OpenAPI.
type BytesBody struct {
	Data        []byte
	ContentType string
}

func (BytesBody) ConsumesBody() bool { return true }

func (b *BytesBody) ExtractRequest(ctx *Ctx) error {
	b.ContentType = strings.TrimSpace(ctx.Header("Content-Type"))
	if b.ContentType == "" {
		b.ContentType = "application/octet-stream"
	}
	req := ctx.Request()
	if req == nil || req.Body == nil {
		return nil
	}
	br := newBoundedBodyReader(req.Body, defaultMultipartMaxFileBytes)
	raw, err := io.ReadAll(br)
	if err != nil {
		if isBodyTooLarge(err, br) {
			return payloadTooLargeError()
		}
		return BadRequest("cannot read binary body: %v", err)
	}
	b.Data = raw
	return nil
}

func (BytesBody) OpenAPIRequest(_ *OpenAPISchemaBuilder) OpenAPIRequestSpec {
	return OpenAPIRequestSpec{
		RequestBody: &OpenAPIRequestBody{
			Required: true,
			Content: map[string]OpenAPIMediaType{
				"application/octet-stream": {Schema: map[string]any{"type": "string", "format": "binary"}},
			},
		},
	}
}

/* ───────────────────────── Form Value Conversion Helpers ───────────────────────── */

func fieldByIndexAlloc(v reflect.Value, index []int) reflect.Value {
	for _, i := range index {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		}
		v = v.Field(i)
	}
	return v
}

func applyFormDefaults(elem reflect.Value, plan *formStructPlan, seen map[string]bool) error {
	for i := range plan.fields {
		fp := &plan.fields[i]
		if fp.preset == "" || (seen != nil && seen[fp.name]) {
			continue
		}
		if fp.kind != formFieldScalar && fp.kind != formFieldSlice {
			continue
		}
		fv := fieldByIndexAlloc(elem, fp.index)
		if fp.kind == formFieldSlice {
			parts := strings.Split(fp.preset, ",")
			vals := make([]string, 0, len(parts))
			for _, p := range parts {
				if trimmed := strings.TrimSpace(p); trimmed != "" {
					vals = append(vals, trimmed)
				}
			}
			if err := setFormValues(fv, fp, vals); err != nil {
				return BadRequest("invalid default for form field %s: %v", fp.name, err)
			}
		} else {
			if err := setExtendedFieldFromString(fv, fp.preset); err != nil {
				return BadRequest("invalid default for form field %s: %v", fp.name, err)
			}
		}
	}
	return nil
}

func setFormValues(fv reflect.Value, fp *formFieldPlan, vals []string) error {
	if len(vals) == 0 {
		return nil
	}
	if fp.kind == formFieldSlice {
		slice := reflect.MakeSlice(fv.Type(), 0, len(vals))
		for _, raw := range vals {
			elem := reflect.New(fv.Type().Elem()).Elem()
			if err := setExtendedFieldFromString(elem, raw); err != nil {
				return err
			}
			slice = reflect.Append(slice, elem)
		}
		fv.Set(slice)
		return nil
	}
	return setExtendedFieldFromString(fv, vals[0])
}

func appendFieldFromString(fv reflect.Value, raw string) error {
	elem := reflect.New(fv.Type().Elem()).Elem()
	if err := setExtendedFieldFromString(elem, raw); err != nil {
		return err
	}
	fv.Set(reflect.Append(fv, elem))
	return nil
}

func setExtendedFieldFromString(fv reflect.Value, raw string) error {
	if fv.Kind() == reflect.Pointer {
		ptr := reflect.New(fv.Type().Elem())
		if err := setExtendedFieldFromString(ptr.Elem(), raw); err != nil {
			return err
		}
		fv.Set(ptr)
		return nil
	}
	if fv.Type() == timeType {
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339, time.DateOnly} {
			if parsed, err := time.Parse(layout, raw); err == nil {
				fv.Set(reflect.ValueOf(parsed))
				return nil
			}
		}
		return fmt.Errorf("invalid time %q (expected RFC3339 or YYYY-MM-DD)", raw)
	}
	if fv.CanAddr() && fv.Addr().Type().Implements(textUnmarshalerType) {
		return fv.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(raw))
	}
	return setFieldFromString(fv, raw)
}

/* ───────────────────────── Form / Multipart OpenAPI Schema Builder ───────────────────────── */

func buildFormSchema(
	t reflect.Type,
	schemas map[string]any,
	isMultipart bool,
	overrides map[string]FieldLimit,
	encoding map[string]map[string]any,
) map[string]any {
	rt := derefType(t)
	plan := formPlanFor(rt)
	props := make(map[string]any, len(plan.fields))
	var required []string

	for i := range plan.fields {
		fp := &plan.fields[i]
		sf := fp.structField
		vTag := sf.Tag.Get("validate")
		override, hasOverride := overrides[fp.name]
		fl := mergeFieldLimit(fp.limit, override, hasOverride)

		var prop map[string]any
		switch fp.kind {
		case formFieldMultipartFile, formFieldUploadedFile:
			prop = map[string]any{"type": "string", "format": "binary"}
			if len(fl.AllowedMIME) == 1 && !strings.Contains(fl.AllowedMIME[0], "*") {
				prop["contentMediaType"] = fl.AllowedMIME[0]
			}
			if isMultipart && encoding != nil && len(fl.AllowedMIME) > 0 {
				encoding[fp.name] = map[string]any{"contentType": strings.Join(fl.AllowedMIME, ", ")}
			}
		case formFieldMultipartFileSlice, formFieldUploadedFileSlice:
			item := map[string]any{"type": "string", "format": "binary"}
			if len(fl.AllowedMIME) == 1 && !strings.Contains(fl.AllowedMIME[0], "*") {
				item["contentMediaType"] = fl.AllowedMIME[0]
			}
			prop = map[string]any{"type": "array", "items": item}
			if fl.MaxCount > 0 {
				prop["maxItems"] = fl.MaxCount
			}
			applyValidateToSchema(prop, vTag)
			if isMultipart && encoding != nil && len(fl.AllowedMIME) > 0 {
				encoding[fp.name] = map[string]any{"contentType": strings.Join(fl.AllowedMIME, ", ")}
			}
		case formFieldJSON:
			prop = typeToSchema(sf.Type, vTag, schemas)
			if isMultipart && encoding != nil {
				encoding[fp.name] = map[string]any{"contentType": "application/json"}
			}
		default:
			prop = typeToSchema(sf.Type, vTag, schemas)
			if fp.kind == formFieldSlice && fl.MaxCount > 0 {
				if _, exists := prop["maxItems"]; !exists {
					prop["maxItems"] = fl.MaxCount
				}
			}
		}

		applyTagMetadataToSchema(prop, sf)
		props[fp.name] = prop
		if hasValidateRule(vTag, "required") {
			required = append(required, fp.name)
		}
	}

	sort.Strings(required)
	bodySchema := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		bodySchema["required"] = required
	}
	if name := sanitizeSchemaName(schemaNameFor(rt)); name != "" {
		if isMultipart {
			name += ".Multipart"
		} else {
			name += ".Form"
		}
		schemas[name] = bodySchema
		return map[string]any{"$ref": "#/components/schemas/" + name}
	}
	return bodySchema
}
