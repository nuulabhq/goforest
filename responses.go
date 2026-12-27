package forest

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
)

/* ───────────────────────── OpenAPI Contract Interfaces ───────────────────────── */

// OpenAPISchemaBuilder builds and registers OpenAPI 3.1 schemas for Go types
// inside [OpenAPIRequestDescriber] and [OpenAPIResponseDescriber] implementations.
type OpenAPISchemaBuilder struct {
	schemas map[string]any
}

// SchemaFor returns an OpenAPI 3.1 schema (or component $ref) for t.
func (b *OpenAPISchemaBuilder) SchemaFor(t reflect.Type) map[string]any {
	if b == nil || b.schemas == nil {
		return typeToSchema(t, "", map[string]any{})
	}
	return typeToSchema(t, "", b.schemas)
}

// SchemaOf returns an OpenAPI 3.1 schema (or component $ref) for the type of v.
func (b *OpenAPISchemaBuilder) SchemaOf(v any) map[string]any {
	if v == nil {
		return map[string]any{"type": "object"}
	}
	return b.SchemaFor(reflect.TypeOf(v))
}

// RegisterSchema stores a named schema in components.schemas and returns a $ref to it.
// If name is empty, schema is returned inline.
func (b *OpenAPISchemaBuilder) RegisterSchema(name string, schema map[string]any) map[string]any {
	name = sanitizeSchemaName(name)
	if name == "" || b == nil || b.schemas == nil {
		return schema
	}
	b.schemas[name] = schema
	return map[string]any{"$ref": "#/components/schemas/" + name}
}

// OpenAPIParameter describes one OpenAPI 3.1 parameter (path, query, header, or cookie).
type OpenAPIParameter struct {
	Name        string
	In          string // "path", "query", "header", or "cookie"
	Required    bool
	Description string
	Schema      map[string]any
	Example     any
}

// OpenAPIMediaType describes one media type entry in an OpenAPI requestBody or response.
type OpenAPIMediaType struct {
	Schema   map[string]any
	Encoding map[string]map[string]any
	Example  any
	Examples map[string]any
}

// OpenAPIRequestBody describes an OpenAPI 3.1 requestBody object.
type OpenAPIRequestBody struct {
	Description string
	Required    bool
	Content     map[string]OpenAPIMediaType
}

// OpenAPIRequestSpec describes parameters and/or a requestBody contributed by a
// custom [RequestExtractor] or typed request wrapper.
type OpenAPIRequestSpec struct {
	Parameters  []OpenAPIParameter
	RequestBody *OpenAPIRequestBody
}

// OpenAPIRequestDescriber can be implemented by custom [RequestExtractor] types
// to declare accurate OpenAPI 3.1 parameters, media types, schemas, and examples.
type OpenAPIRequestDescriber interface {
	OpenAPIRequest(b *OpenAPISchemaBuilder) OpenAPIRequestSpec
}

// OpenAPIHeader describes one OpenAPI 3.1 response header.
type OpenAPIHeader struct {
	Description string
	Required    bool
	Schema      map[string]any
	Example     any
}

// OpenAPIResponseSpec describes an OpenAPI 3.1 response contributed by a typed
// response implementing [OpenAPIResponseDescriber].
type OpenAPIResponseSpec struct {
	Status      int // 0 uses the route default (201 for POST, 200 otherwise)
	Description string
	Headers     map[string]OpenAPIHeader
	Content     map[string]OpenAPIMediaType
}

// OpenAPIResponseDescriber can be implemented by typed responses to declare exact
// OpenAPI 3.1 status codes, headers, media types, schemas, and examples.
type OpenAPIResponseDescriber interface {
	OpenAPIResponse(b *OpenAPISchemaBuilder, defaultStatus int) OpenAPIResponseSpec
}

// OpenAPIExampleProvider can be implemented by any request or response DTO to
// attach a concrete example value to its generated OpenAPI media type object.
type OpenAPIExampleProvider interface {
	OpenAPIExample() any
}

/* ───────────────────────── Typed Response Contracts ───────────────────────── */

// ResponseWriter is implemented by typed response values that write themselves
// to [*Ctx] with their own status code, headers, and media type instead of
// Forest's default JSON serialization.
type ResponseWriter interface {
	WriteResponse(ctx *Ctx, defaultStatus int) error
}

// MediaType defines a compile-time MIME media type marker for generic typed
// responses such as [DownloadAs].
type MediaType interface {
	MediaType() string
}

// MediaPlainText declares text/plain responses.
type MediaPlainText struct{}

func (MediaPlainText) MediaType() string { return "text/plain" }

// MediaHTML declares text/html responses.
type MediaHTML struct{}

func (MediaHTML) MediaType() string { return "text/html" }

// MediaCSV declares text/csv responses.
type MediaCSV struct{}

func (MediaCSV) MediaType() string { return "text/csv" }

// MediaXML declares application/xml responses.
type MediaXML struct{}

func (MediaXML) MediaType() string { return "application/xml" }

// MediaPDF declares application/pdf responses.
type MediaPDF struct{}

func (MediaPDF) MediaType() string { return "application/pdf" }

// MediaOctetStream declares application/octet-stream responses.
type MediaOctetStream struct{}

func (MediaOctetStream) MediaType() string { return "application/octet-stream" }

func applyResponseHeaders(ctx *Ctx, headers map[string]string) {
	for k, v := range headers {
		ctx.SetHeader(k, v)
	}
}

func resolveResponseStatus(explicit, defaultStatus int) int {
	if explicit > 0 {
		return explicit
	}
	if defaultStatus > 0 {
		return defaultStatus
	}
	return http.StatusOK
}

// TextResponse writes a typed text/plain response and documents text/plain in OpenAPI.
type TextResponse struct {
	Status  int
	Body    string
	Headers map[string]string
}

func (r TextResponse) WriteResponse(ctx *Ctx, defaultStatus int) error {
	applyResponseHeaders(ctx, r.Headers)
	return ctx.Text(resolveResponseStatus(r.Status, defaultStatus), r.Body)
}

func (TextResponse) OpenAPIResponse(_ *OpenAPISchemaBuilder, defaultStatus int) OpenAPIResponseSpec {
	return OpenAPIResponseSpec{
		Status: defaultStatus,
		Content: map[string]OpenAPIMediaType{
			"text/plain": {Schema: map[string]any{"type": "string"}},
		},
	}
}

// HTMLResponse writes a typed text/html response and documents text/html in OpenAPI.
type HTMLResponse struct {
	Status  int
	Body    string
	Headers map[string]string
}

func (r HTMLResponse) WriteResponse(ctx *Ctx, defaultStatus int) error {
	applyResponseHeaders(ctx, r.Headers)
	return ctx.HTML(resolveResponseStatus(r.Status, defaultStatus), r.Body)
}

func (HTMLResponse) OpenAPIResponse(_ *OpenAPISchemaBuilder, defaultStatus int) OpenAPIResponseSpec {
	return OpenAPIResponseSpec{
		Status: defaultStatus,
		Content: map[string]OpenAPIMediaType{
			"text/html": {Schema: map[string]any{"type": "string"}},
		},
	}
}

// BinaryResponse writes raw bytes with a Content-Type (default application/octet-stream)
// and documents a binary schema in OpenAPI.
type BinaryResponse struct {
	Status      int
	ContentType string
	Data        []byte
	Headers     map[string]string
}

func (r BinaryResponse) WriteResponse(ctx *Ctx, defaultStatus int) error {
	applyResponseHeaders(ctx, r.Headers)
	ct := r.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	return ctx.Bytes(resolveResponseStatus(r.Status, defaultStatus), ct, r.Data)
}

func (BinaryResponse) OpenAPIResponse(_ *OpenAPISchemaBuilder, defaultStatus int) OpenAPIResponseSpec {
	return OpenAPIResponseSpec{
		Status: defaultStatus,
		Content: map[string]OpenAPIMediaType{
			"application/octet-stream": {
				Schema: map[string]any{"type": "string", "format": "binary"},
			},
		},
	}
}

// DownloadResponse writes a downloadable file response (in-memory bytes or a
// streamed io.Reader) with Content-Disposition and Content-Type headers.
// When Status is 0 it defaults to 200 OK for both GET and POST routes so runtime
// behavior and OpenAPI match.
type DownloadResponse struct {
	Status      int
	Filename    string
	Disposition string // overrides default attachment disposition when non-empty
	ContentType string // default "application/octet-stream"
	Data        []byte
	Reader      io.Reader // streamed when non-nil; auto-closed if it implements io.Closer
	Length      int64     // optional Content-Length (> 0)
	Headers     map[string]string
}

func (r DownloadResponse) WriteResponse(ctx *Ctx, _ int) error {
	if r.Reader != nil {
		if closer, ok := r.Reader.(io.Closer); ok {
			defer closer.Close()
		}
	}
	applyResponseHeaders(ctx, r.Headers)
	ct := r.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	if r.Disposition != "" {
		ctx.SetHeader("Content-Disposition", r.Disposition)
	} else if r.Filename != "" {
		ctx.SetHeader("Content-Disposition", formatAttachmentDisposition(r.Filename))
	}
	status := resolveResponseStatus(r.Status, http.StatusOK)
	if r.Reader != nil {
		if r.Length > 0 {
			ctx.SetHeader("Content-Length", strconv.FormatInt(r.Length, 10))
		}
		return ctx.Stream(status, ct, r.Reader)
	}
	if r.Length > 0 {
		ctx.SetHeader("Content-Length", strconv.FormatInt(r.Length, 10))
	} else if len(r.Data) > 0 {
		ctx.SetHeader("Content-Length", strconv.Itoa(len(r.Data)))
	}
	return ctx.Bytes(status, ct, r.Data)
}

func (DownloadResponse) OpenAPIResponse(_ *OpenAPISchemaBuilder, _ int) OpenAPIResponseSpec {
	return downloadOpenAPIResponse("application/octet-stream")
}

// DownloadAs is a [DownloadResponse] parameterized by a compile-time [MediaType]
// marker (e.g. [MediaCSV], [MediaPDF], or a custom type) so the exact output
// media type is enforced at runtime and documented in OpenAPI.
type DownloadAs[M MediaType] struct {
	DownloadResponse
}

func (r DownloadAs[M]) WriteResponse(ctx *Ctx, defaultStatus int) error {
	dl := r.DownloadResponse
	var marker M
	expected := strings.TrimSpace(marker.MediaType())
	if expected == "" {
		expected = "application/octet-stream"
	}
	if dl.ContentType == "" {
		dl.ContentType = expected
	} else {
		gotMedia, _, err := mime.ParseMediaType(dl.ContentType)
		if err != nil || !strings.EqualFold(gotMedia, expected) {
			return InternalServerError("download response Content-Type %q conflicts with declared media type %q", dl.ContentType, expected)
		}
	}
	return dl.WriteResponse(ctx, defaultStatus)
}

func (DownloadAs[M]) OpenAPIResponse(_ *OpenAPISchemaBuilder, _ int) OpenAPIResponseSpec {
	var marker M
	mt := marker.MediaType()
	if mt == "" {
		mt = "application/octet-stream"
	}
	return downloadOpenAPIResponse(mt)
}

func downloadOpenAPIResponse(mediaType string) OpenAPIResponseSpec {
	return OpenAPIResponseSpec{
		Status:      http.StatusOK,
		Description: http.StatusText(http.StatusOK),
		Headers: map[string]OpenAPIHeader{
			"Content-Disposition": {
				Description: "Attachment disposition and suggested filename.",
				Schema:      map[string]any{"type": "string"},
				Example:     `attachment; filename="download.bin"`,
			},
		},
		Content: map[string]OpenAPIMediaType{
			mediaType: {
				Schema: map[string]any{"type": "string", "format": "binary"},
			},
		},
	}
}

func formatAttachmentDisposition(filename string) string {
	safe := filepath.Base(filename)
	safe = strings.NewReplacer(`"`, "", "\r", "", "\n", "").Replace(safe)
	if safe == "" || safe == "." || safe == ".." {
		safe = "download"
	}
	if strings.ContainsAny(safe, "\\\t") || strings.IndexFunc(safe, func(r rune) bool { return r < 32 || r >= 127 }) >= 0 {
		return mime.FormatMediaType("attachment", map[string]string{"filename": safe})
	}
	return fmt.Sprintf(`attachment; filename="%s"`, safe)
}

// XMLResponse marshals Value as application/xml and documents an XML schema in OpenAPI.
type XMLResponse[T any] struct {
	Status  int
	Value   T
	Headers map[string]string
}

func (r XMLResponse[T]) WriteResponse(ctx *Ctx, defaultStatus int) error {
	data, err := xml.Marshal(r.Value)
	if err != nil {
		return InternalServerError("failed to encode XML response").WithCause(err)
	}
	applyResponseHeaders(ctx, r.Headers)
	return ctx.Bytes(resolveResponseStatus(r.Status, defaultStatus), "application/xml; charset=utf-8", data)
}

func (XMLResponse[T]) OpenAPIResponse(b *OpenAPISchemaBuilder, defaultStatus int) OpenAPIResponseSpec {
	t := TypeOf[T]()
	mt := OpenAPIMediaType{
		Schema: xmlTypeToSchema(t, b.schemas),
	}
	if ex, ok := exampleFromType(t); ok {
		mt.Example = ex
	}
	return OpenAPIResponseSpec{
		Status: defaultStatus,
		Content: map[string]OpenAPIMediaType{
			"application/xml": mt,
		},
	}
}

// JSONResponse writes Value as application/json with an optional explicit status
// code and response headers while preserving T's OpenAPI schema.
type JSONResponse[T any] struct {
	Status  int
	Value   T
	Headers map[string]string
}

func (r JSONResponse[T]) WriteResponse(ctx *Ctx, defaultStatus int) error {
	applyResponseHeaders(ctx, r.Headers)
	return ctx.JSON(resolveResponseStatus(r.Status, defaultStatus), r.Value)
}

func (JSONResponse[T]) OpenAPIResponse(b *OpenAPISchemaBuilder, defaultStatus int) OpenAPIResponseSpec {
	t := TypeOf[T]()
	mt := OpenAPIMediaType{
		Schema: b.SchemaFor(t),
	}
	if ex, ok := exampleFromType(t); ok {
		mt.Example = ex
	}
	return OpenAPIResponseSpec{
		Status: defaultStatus,
		Content: map[string]OpenAPIMediaType{
			"application/json": mt,
		},
	}
}

// NoContentResponse writes an empty response (default 204 No Content) with
// optional headers and documents 204 in OpenAPI with no content body.
type NoContentResponse struct {
	Status  int
	Headers map[string]string
}

func (r NoContentResponse) WriteResponse(ctx *Ctx, _ int) error {
	applyResponseHeaders(ctx, r.Headers)
	return ctx.Status(resolveResponseStatus(r.Status, http.StatusNoContent))
}

func (NoContentResponse) OpenAPIResponse(_ *OpenAPISchemaBuilder, _ int) OpenAPIResponseSpec {
	return OpenAPIResponseSpec{
		Status:      http.StatusNoContent,
		Description: http.StatusText(http.StatusNoContent),
	}
}

// RedirectResponse issues an HTTP redirect (default 302 Found) and documents
// the Location header in OpenAPI.
type RedirectResponse struct {
	Status   int
	Location string
	Headers  map[string]string
}

func (r RedirectResponse) WriteResponse(ctx *Ctx, _ int) error {
	applyResponseHeaders(ctx, r.Headers)
	return ctx.Redirect(resolveResponseStatus(r.Status, http.StatusFound), r.Location)
}

func (RedirectResponse) OpenAPIResponse(_ *OpenAPISchemaBuilder, _ int) OpenAPIResponseSpec {
	return OpenAPIResponseSpec{
		Status:      http.StatusFound,
		Description: http.StatusText(http.StatusFound),
		Headers: map[string]OpenAPIHeader{
			"Location": {
				Description: "Target redirect URL.",
				Required:    true,
				Schema:      map[string]any{"type": "string", "format": "uri-reference"},
			},
		},
	}
}

/* ───────────────────────── Response Dispatch Helpers ───────────────────────── */

var (
	responseWriterType          = reflect.TypeFor[ResponseWriter]()
	openAPIResponseDescriberTyp = reflect.TypeFor[OpenAPIResponseDescriber]()
	streamableFileType          = reflect.TypeFor[StreamableFile]()
	openAPIExampleProviderType  = reflect.TypeFor[OpenAPIExampleProvider]()
)

func writeTypedResponse(ctx *Ctx, defaultStatus int, res any) error {
	if res == nil {
		return ctx.JSON(defaultStatus, nil)
	}
	// Handle nil pointer to a ResponseWriter or *StreamableFile without panicking.
	rv := reflect.ValueOf(res)
	if rv.Kind() == reflect.Pointer && rv.IsNil() {
		return ctx.JSON(defaultStatus, res)
	}
	if rw, ok := res.(ResponseWriter); ok {
		return rw.WriteResponse(ctx, defaultStatus)
	}
	switch sf := res.(type) {
	case *StreamableFile:
		return ctx.SendStream(sf)
	case StreamableFile:
		return ctx.SendStream(&sf)
	}
	return ctx.JSON(defaultStatus, res)
}

func exampleFromType(t reflect.Type) (any, bool) {
	if t == nil {
		return nil, false
	}
	base := derefType(t)
	if base == nil {
		return nil, false
	}
	if base.Implements(openAPIExampleProviderType) {
		ex := reflect.Zero(base).Interface().(OpenAPIExampleProvider).OpenAPIExample()
		return ex, ex != nil
	}
	ptrType := reflect.PointerTo(base)
	if ptrType.Implements(openAPIExampleProviderType) {
		ex := reflect.New(base).Interface().(OpenAPIExampleProvider).OpenAPIExample()
		return ex, ex != nil
	}
	return nil, false
}

func xmlTypeToSchema(t reflect.Type, schemas map[string]any) map[string]any {
	t = derefType(t)
	if t == nil {
		return map[string]any{"type": "object"}
	}
	if t.Kind() != reflect.Struct || (t.PkgPath() == "time" && t.Name() == "Time") {
		return typeToSchema(t, "", schemas)
	}
	name := sanitizeSchemaName(schemaNameFor(t))
	if name != "" {
		xmlName := name + ".XML"
		if _, exists := schemas[xmlName]; !exists {
			schemas[xmlName] = map[string]any{"type": "object"}
			schemas[xmlName] = xmlStructToSchema(t, schemas)
		}
		return map[string]any{"$ref": "#/components/schemas/" + xmlName}
	}
	return xmlStructToSchema(t, schemas)
}

func xmlStructToSchema(t reflect.Type, schemas map[string]any) map[string]any {
	props := make(map[string]any)
	var req []string
	var rootName string
	for i := 0; i < t.NumField(); i++ {
		sf := t.Field(i)
		if sf.Type == reflect.TypeFor[xml.Name]() {
			if n, _, _ := strings.Cut(sf.Tag.Get("xml"), ","); n != "" && n != "-" {
				rootName = n
			}
			continue
		}
		if !sf.IsExported() {
			continue
		}
		xmlTag := sf.Tag.Get("xml")
		if xmlTag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(xmlTag, ",")
		if name == "" {
			name = sf.Name
		}
		vTag := sf.Tag.Get("validate")
		propSchema := xmlFieldSchema(sf, vTag, schemas)
		if strings.Contains(opts, "attr") {
			propSchema["xml"] = map[string]any{"attribute": true}
		}
		props[name] = propSchema
		if hasValidateRule(vTag, "required") {
			req = append(req, name)
		}
	}
	out := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if rootName != "" {
		out["xml"] = map[string]any{"name": rootName}
	}
	if len(req) > 0 {
		out["required"] = req
	}
	return out
}

func xmlFieldSchema(sf reflect.StructField, vTag string, schemas map[string]any) map[string]any {
	s := typeToSchema(sf.Type, vTag, schemas)
	applyTagMetadataToSchema(s, sf)
	return s
}

func sanitizeSchemaName(name string) string {
	if name == "" {
		return ""
	}
	needsClean := false
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_') {
			needsClean = true
			break
		}
	}
	if !needsClean {
		return name
	}
	var b bytes.Buffer
	b.Grow(len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}
