package forest_test

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
	foresttest "github.com/nuulabhq/goforest/testing"
)

/* ───────────────────────── Test Helpers & Fixtures ───────────────────────── */

type tenantHeaderExtractor struct {
	TenantID string
}

func (t *tenantHeaderExtractor) ExtractRequest(c *forest.Ctx) error {
	id := strings.TrimSpace(c.Header("X-Tenant-ID"))
	if id == "" {
		return forest.Unauthorized("missing X-Tenant-ID header")
	}
	t.TenantID = id
	return nil
}

func (tenantHeaderExtractor) OpenAPIRequest(_ *forest.OpenAPISchemaBuilder) forest.OpenAPIRequestSpec {
	return forest.OpenAPIRequestSpec{
		Parameters: []forest.OpenAPIParameter{{
			Name:        "X-Tenant-ID",
			In:          "header",
			Required:    true,
			Description: "Tenant identifier",
			Schema:      map[string]any{"type": "string"},
			Example:     "acme",
		}},
	}
}

type actorHeader string

func (a *actorHeader) ExtractRequest(c *forest.Ctx) error {
	v := strings.TrimSpace(c.Header("X-Actor"))
	if v == "" {
		return forest.Unauthorized("missing X-Actor header")
	}
	*a = actorHeader(v)
	return nil
}

func (a actorHeader) Validate() error {
	if string(a) == "banned" {
		return forest.ValidationErrors{{Field: "X-Actor", Rule: "allowed", Message: "X-Actor is banned"}}
	}
	return nil
}

func (actorHeader) OpenAPIRequest(_ *forest.OpenAPISchemaBuilder) forest.OpenAPIRequestSpec {
	return forest.OpenAPIRequestSpec{
		Parameters: []forest.OpenAPIParameter{{
			Name:     "X-Actor",
			In:       "header",
			Required: true,
			Schema:   map[string]any{"type": "string"},
			Example:  "ranger-1",
		}},
	}
}

type upperTag string

func (u *upperTag) UnmarshalText(text []byte) error {
	s := strings.TrimSpace(string(text))
	if s == "" {
		return errors.New("empty tag")
	}
	*u = upperTag(strings.ToUpper(s))
	return nil
}

type multipartPartSpec struct {
	field       string
	filename    string
	contentType string
	body        []byte
}

func buildMultipartBody(t *testing.T, parts ...multipartPartSpec) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for _, p := range parts {
		var (
			pw  io.Writer
			err error
		)
		if p.filename != "" {
			if p.contentType != "" {
				h := make(textproto.MIMEHeader)
				h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q; filename=%q`, p.field, p.filename))
				h.Set("Content-Type", p.contentType)
				pw, err = w.CreatePart(h)
			} else {
				pw, err = w.CreateFormFile(p.field, p.filename)
			}
		} else {
			if p.contentType != "" {
				h := make(textproto.MIMEHeader)
				h.Set("Content-Disposition", fmt.Sprintf(`form-data; name=%q`, p.field))
				h.Set("Content-Type", p.contentType)
				pw, err = w.CreatePart(h)
			} else {
				pw, err = w.CreateFormField(p.field)
			}
		}
		if err != nil {
			t.Fatalf("create multipart part %q: %v", p.field, err)
		}
		if _, err := pw.Write(p.body); err != nil {
			t.Fatalf("write multipart part %q: %v", p.field, err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	return w.FormDataContentType(), buf.Bytes()
}

type trackingBodyReader struct {
	data []byte
	read atomic.Bool
}

func (r *trackingBodyReader) Read(p []byte) (int, error) {
	r.read.Store(true)
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func (r *trackingBodyReader) Close() error { return nil }

/* ───────────────────────── 1. Composable Extraction & Body Ownership ───────────────────────── */

func TestComposableExtractionAndBodyOwnership(t *testing.T) {
	type CreateItemPayload struct {
		Name string `json:"name" validate:"required,min=2" example:"Lantern"`
	}
	type CreateItemRequest struct {
		Tenant tenantHeaderExtractor
		Actor  actorHeader
		Zone   string `path:"zone" validate:"required" example:"north"`
		DryRun bool   `query:"dry_run" default:"false"`
		Theme  string `cookie:"theme" default:"pine"`
		Body   forest.JSONBody[CreateItemPayload]
	}
	type CreateItemResult struct {
		Tenant string `json:"tenant"`
		Actor  string `json:"actor"`
		Zone   string `json:"zone"`
		DryRun bool   `json:"dry_run"`
		Theme  string `json:"theme"`
		Name   string `json:"name"`
	}

	app := forest.New(nil)
	app.Router().POST("/zones/:zone/items", forest.Handle(func(c *forest.Ctx, req CreateItemRequest) (CreateItemResult, error) {
		return CreateItemResult{
			Tenant: req.Tenant.TenantID,
			Actor:  string(req.Actor),
			Zone:   req.Zone,
			DryRun: req.DryRun,
			Theme:  req.Theme,
			Name:   req.Body.Value.Name,
		}, nil
	})).Pipes(forest.TrimStringsPipe())

	// Missing header extractor fails BEFORE body is read.
	bodyReader := &trackingBodyReader{data: []byte(`{"name":"Tent"}`)}
	req := httptest.NewRequest(http.MethodPost, "/zones/north/items", bodyReader)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on missing tenant header, got %d: %s", rec.Code, rec.Body.String())
	}
	if bodyReader.read.Load() {
		t.Fatal("body must not be read when a preceding RequestExtractor fails")
	}

	// Wrong Content-Type on JSONBody -> 415.
	ta := foresttest.New(t, nil)
	ta.App().Router().POST("/zones/:zone/items", forest.Handle(func(c *forest.Ctx, req CreateItemRequest) (CreateItemResult, error) {
		return CreateItemResult{
			Tenant: req.Tenant.TenantID,
			Actor:  string(req.Actor),
			Zone:   req.Zone,
			DryRun: req.DryRun,
			Theme:  req.Theme,
			Name:   req.Body.Value.Name,
		}, nil
	})).Pipes(forest.TrimStringsPipe()).Use(forest.BodyLimit(64))

	ta.Post("/zones/north/items").
		Header("X-Tenant-ID", "acme").
		Header("X-Actor", "ranger").
		Body("text/plain", []byte("not json")).
		Do().ExpectStatus(http.StatusUnsupportedMediaType)

	// BodyLimit exceeded on JSONBody -> 413.
	ta.Post("/zones/north/items").
		Header("X-Tenant-ID", "acme").
		Header("X-Actor", "ranger").
		Body("application/json", []byte(`{"name":"`+strings.Repeat("a", 80)+`"}`)).
		Do().ExpectStatus(http.StatusRequestEntityTooLarge)

	// Validatable custom extractor + DTO validation both run cleanly with clean field names.
	ta.Post("/zones/north/items").
		Header("X-Tenant-ID", "acme").
		Header("X-Actor", "banned").
		JSON(map[string]string{"name": " x "}).
		Do().ExpectStatus(http.StatusUnprocessableEntity).
		ExpectBodyContains(`"field":"name"`).
		ExpectBodyContains(`"field":"X-Actor"`)

	// Full valid request with cookie and TrimStringsPipe.
	httpReq := httptest.NewRequest(http.MethodPost, "/zones/north/items?dry_run=true", strings.NewReader(`{"name":"  Compass  "}`))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Tenant-ID", "acme")
	httpReq.Header.Set("X-Actor", "ranger")
	httpReq.AddCookie(&http.Cookie{Name: "theme", Value: "moss"})
	rec = httptest.NewRecorder()
	ta.App().ServeHTTP(rec, httpReq)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var got CreateItemResult
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	want := CreateItemResult{Tenant: "acme", Actor: "ranger", Zone: "north", DryRun: true, Theme: "moss", Name: "Compass"}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestBodyConsumerConflictsFailFast(t *testing.T) {
	type FormA struct {
		A string `form:"a"`
	}
	type FormB struct {
		B string `form:"b"`
	}
	type TwoBodies struct {
		First  forest.Form[FormA]
		Second forest.Multipart[FormB]
	}
	type MixedJSONAndForm struct {
		Title string
		Body  forest.Form[FormA]
	}
	type BadLimitTag struct {
		Name string `form:"name" limit:"unknown_key=1"`
	}
	type AnonymousEmbeddedExtractor struct {
		tenantHeaderExtractor
		Zone string `path:"zone"`
	}

	assertPanics := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if r := recover(); r == nil {
				t.Fatalf("%s: expected panic, got none", name)
			}
		}()
		fn()
	}

	assertPanics("two body extractors", func() {
		forest.Handle(func(c *forest.Ctx, req TwoBodies) (string, error) { return "", nil })
	})
	assertPanics("implicit JSON mixed with Form", func() {
		forest.Handle(func(c *forest.Ctx, req MixedJSONAndForm) (string, error) { return "", nil })
	})
	assertPanics("BodyExtractor inside HandleJSON", func() {
		forest.HandleJSON(func(c *forest.Ctx, req forest.Form[FormA]) (string, error) { return "", nil })
	})
	assertPanics("BodyExtractor inside StrictJSON", func() {
		forest.StrictJSON(func(c *forest.Ctx, req forest.Form[FormA]) (string, error) { return "", nil })
	})
	assertPanics("invalid limit tag", func() {
		forest.Handle(func(c *forest.Ctx, req forest.Form[BadLimitTag]) (string, error) { return "", nil })
	})
	assertPanics("anonymous embedded extractor with sibling fields", func() {
		forest.Handle(func(c *forest.Ctx, req AnonymousEmbeddedExtractor) (string, error) { return "", nil })
	})
}

func TestNonBodyExtractorWorksWithHandleJSONAndStrictJSON(t *testing.T) {
	type Payload struct {
		Tenant tenantHeaderExtractor `json:"-"`
		Title  string                `json:"title" validate:"required"`
	}
	app := forest.New(nil)
	app.Router().POST("/strict", forest.StrictJSON(func(c *forest.Ctx, p Payload) (map[string]string, error) {
		return map[string]string{"tenant": p.Tenant.TenantID, "title": p.Title}, nil
	}))
	app.Router().POST("/json", forest.HandleJSON(func(c *forest.Ctx, p Payload) (map[string]string, error) {
		return map[string]string{"tenant": p.Tenant.TenantID, "title": p.Title}, nil
	}))

	api := e2e.Start(t, app)
	for _, p := range []string{"/strict", "/json"} {
		api.Post(p).JSON(map[string]string{"title": "Cedar"}).Do().ExpectStatus(http.StatusUnauthorized)
		api.Post(p).Header("X-Tenant-ID", "acme").JSON(map[string]string{"title": "Cedar"}).Do().
			ExpectStatus(http.StatusCreated).
			ExpectJSONPath("$.tenant", "acme").
			ExpectJSONPath("$.title", "Cedar")
	}
}

/* ───────────────────────── 2. Typed URL-Encoded Form Binding ───────────────────────── */

type signupForm struct {
	Email    string    `form:"email" validate:"required,email" limit:"max_bytes=64" example:"ada@example.com"`
	Age      int       `form:"age" validate:"required,min=18,max=120" example:"29"`
	Notify   bool      `form:"notify" default:"true"`
	Tags     []string  `form:"tags" limit:"max_bytes=16,max_count=3"`
	Started  time.Time `form:"started"`
	Code     upperTag  `form:"code"`
	Nickname *string   `form:"nickname"`
}

func (s signupForm) FormLimits() forest.FormLimits {
	return forest.FormLimits{
		MaxBodyBytes:  512,
		MaxFields:     10,
		RejectUnknown: true,
	}
}

func (s signupForm) Validate() error {
	if s.Email == "blocked@example.com" {
		return forest.ValidationErrors{{Field: "email", Rule: "allowed", Message: "email is blocked"}}
	}
	return nil
}

func (signupForm) OpenAPIExample() any {
	return map[string]any{
		"email":  "ada@example.com",
		"age":    29,
		"notify": true,
		"tags":   []string{"trails", "maps"},
	}
}

func TestTypedURLEncodedFormBindingAndLimits(t *testing.T) {
	app := forest.New(nil)
	app.Router().POST("/signup", forest.Handle(func(c *forest.Ctx, form forest.Form[signupForm]) (map[string]any, error) {
		v := form.Value
		nick := ""
		if v.Nickname != nil {
			nick = *v.Nickname
		}
		return map[string]any{
			"email":    v.Email,
			"age":      v.Age,
			"notify":   v.Notify,
			"tags":     v.Tags,
			"started":  v.Started.Format(time.DateOnly),
			"code":     string(v.Code),
			"nickname": nick,
		}, nil
	})).Pipes(forest.TrimStringsPipe())

	app.Router().POST("/contact", forest.HandleVoid(func(c *forest.Ctx, form forest.Form[struct {
		Message string `form:"message" validate:"required,min=2"`
	}]) error {
		return nil
	}))

	api := e2e.Start(t, app)

	// Valid URL-encoded form with repeated slice keys, TextUnmarshaler, date, default, pointer, and TrimStringsPipe.
	vals := url.Values{
		"email":    {"  ada@example.com  "},
		"age":      {"29"},
		"tags":     {"go", "forest"},
		"started":  {"2026-12-27"},
		"code":     {"trail-7"},
		"nickname": {"ada"},
	}
	api.Post("/signup").
		Body("application/x-www-form-urlencoded; charset=utf-8", []byte(vals.Encode())).
		Do().ExpectStatus(http.StatusCreated).
		ExpectJSONPath("$.email", "ada@example.com").
		ExpectJSONPath("$.age", 29).
		ExpectJSONPath("$.notify", true).
		ExpectJSONLen("$.tags", 2).
		ExpectJSONPath("$.started", "2026-12-27").
		ExpectJSONPath("$.code", "TRAIL-7").
		ExpectJSONPath("$.nickname", "ada")

	// Wrong Content-Type -> 415.
	api.Post("/signup").JSON(map[string]any{"email": "ada@example.com", "age": 29}).Do().
		ExpectStatus(http.StatusUnsupportedMediaType)

	// Per-field max_bytes exceeded -> 422 with field details.
	tooLongEmail := url.Values{"email": {strings.Repeat("a", 60) + "@example.com"}, "age": {"25"}}
	api.Post("/signup").Body("application/x-www-form-urlencoded", []byte(tooLongEmail.Encode())).Do().
		ExpectStatus(http.StatusUnprocessableEntity).
		ExpectJSONPath("$.details[0].field", "email").
		ExpectJSONPath("$.details[0].rule", "max_bytes")

	// Per-field max_count exceeded -> 422 with field details.
	tooManyTags := url.Values{"email": {"ada@example.com"}, "age": {"25"}, "tags": {"a", "b", "c", "d"}}
	api.Post("/signup").Body("application/x-www-form-urlencoded", []byte(tooManyTags.Encode())).Do().
		ExpectStatus(http.StatusUnprocessableEntity).
		ExpectJSONPath("$.details[0].field", "tags").
		ExpectJSONPath("$.details[0].rule", "max_count")

	// Unknown field when RejectUnknown=true -> 400.
	unknown := url.Values{"email": {"ada@example.com"}, "age": {"25"}, "extra": {"nope"}}
	api.Post("/signup").Body("application/x-www-form-urlencoded", []byte(unknown.Encode())).Do().
		ExpectStatus(http.StatusBadRequest)

	// Total MaxBodyBytes exceeded -> 413.
	huge := "email=" + strings.Repeat("a", 600)
	api.Post("/signup").Body("application/x-www-form-urlencoded", []byte(huge)).Do().
		ExpectStatus(http.StatusRequestEntityTooLarge)

	// Validation error preserves clean form:"..." field names (not "Value.Email") and runs Validatable.
	invalid := url.Values{"email": {"not-an-email"}, "age": {"12"}}
	api.Post("/signup").Body("application/x-www-form-urlencoded", []byte(invalid.Encode())).Do().
		ExpectStatus(http.StatusUnprocessableEntity).
		ExpectBodyContains(`"field":"email"`).
		ExpectBodyContains(`"field":"age"`)

	blocked := url.Values{"email": {"blocked@example.com"}, "age": {"25"}}
	api.Post("/signup").Body("application/x-www-form-urlencoded", []byte(blocked.Encode())).Do().
		ExpectStatus(http.StatusUnprocessableEntity).
		ExpectJSONPath("$.details[0].field", "email").
		ExpectJSONPath("$.details[0].rule", "allowed")

	// HandleVoid with Form[T] -> 204 No Content.
	api.Post("/contact").Body("application/x-www-form-urlencoded", []byte("message=hello")).Do().
		ExpectStatus(http.StatusNoContent)
}

/* ───────────────────────── 3. Typed Multipart Binding, Limits & Cleanup ───────────────────────── */

type reportMeta struct {
	Trail  string `json:"trail" validate:"required" example:"cedar"`
	Rating int    `json:"rating" validate:"required,min=1,max=5" example:"5"`
}

type fieldReportUpload struct {
	Title       string                  `form:"title" validate:"required,min=3,max=40" limit:"max_bytes=48" example:"Cedar ridge conditions"`
	Tags        []string                `form:"tags" limit:"max_bytes=16,max_count=3" example:"dry,clear"`
	Meta        reportMeta              `form:"metadata,json" limit:"max_bytes=256"`
	Report      *forest.MultipartFile   `form:"report" validate:"required" limit:"max_bytes=128,mime=text/plain,ext=.txt,sniff"`
	Attachments []*forest.MultipartFile `form:"attachments" limit:"max_bytes=256,max_count=2,mime=text/plain|application/octet-stream,ext=.txt|.bin"`
}

func (fieldReportUpload) MultipartLimits() forest.MultipartLimits {
	return forest.MultipartLimits{
		MaxBodyBytes:   4096,
		MaxMemoryBytes: 32, // force disk spill for files > 32 bytes to verify temp file cleanup
		MaxParts:       8,
		RejectUnknown:  true,
	}
}

func TestTypedMultipartBindingPerFieldLimitsAndCleanup(t *testing.T) {
	app := forest.New(nil)
	var spilledFile *forest.MultipartFile
	app.Router().POST("/reports", forest.Handle(func(c *forest.Ctx, form forest.Multipart[fieldReportUpload]) (map[string]any, error) {
		v := form.Value
		body, err := v.Report.Bytes()
		if err != nil {
			return nil, err
		}
		spilledFile = v.Report
		return map[string]any{
			"title":       v.Title,
			"trail":       v.Meta.Trail,
			"rating":      v.Meta.Rating,
			"tags":        v.Tags,
			"filename":    v.Report.Filename,
			"size":        v.Report.Size,
			"in_memory":   v.Report.InMemory(),
			"content":     string(body),
			"attachments": len(v.Attachments),
		}, nil
	})).Pipes(forest.TrimStringsPipe())

	// Also verify compatibility with *forest.UploadedFile inside Multipart[T].
	type legacyUpload struct {
		Note string               `form:"note" validate:"required" limit:"max_bytes=32"`
		File *forest.UploadedFile `form:"file" validate:"required" limit:"max_bytes=64,mime=text/plain,ext=.txt,sniff"`
	}
	app.Router().POST("/legacy-upload", forest.Handle(func(c *forest.Ctx, form forest.Multipart[legacyUpload]) (map[string]any, error) {
		data, err := form.Value.File.Bytes()
		if err != nil {
			return nil, err
		}
		return map[string]any{"note": form.Value.Note, "size": len(data)}, nil
	}))

	api := e2e.Start(t, app)

	// 1. Valid upload (> 32 bytes spills to temp file and is cleaned up automatically on handler return).
	spilledPayload := strings.Repeat("trail dry ", 5) // 50 bytes > MaxMemoryBytes(32)
	ct, body := buildMultipartBody(t,
		multipartPartSpec{field: "title", body: []byte("  Cedar Ridge  ")},
		multipartPartSpec{field: "tags", body: []byte("dry")},
		multipartPartSpec{field: "tags", body: []byte("sunny")},
		multipartPartSpec{field: "metadata", contentType: "application/json", body: []byte(`{"trail":"cedar","rating":5}`)},
		multipartPartSpec{field: "report", filename: "cedar.txt", contentType: "application/octet-stream", body: []byte(spilledPayload)},
		multipartPartSpec{field: "attachments", filename: "extra.bin", contentType: "application/octet-stream", body: []byte{1, 2, 3, 4}},
	)
	api.Post("/reports").Body(ct, body).Do().
		ExpectStatus(http.StatusCreated).
		ExpectJSONPath("$.title", "Cedar Ridge").
		ExpectJSONPath("$.trail", "cedar").
		ExpectJSONPath("$.rating", 5).
		ExpectJSONLen("$.tags", 2).
		ExpectJSONPath("$.filename", "cedar.txt").
		ExpectJSONPath("$.size", len(spilledPayload)).
		ExpectJSONPath("$.in_memory", false).
		ExpectJSONPath("$.attachments", 1)

	if spilledFile == nil {
		t.Fatal("expected spilledFile to be captured")
	}
	if _, err := spilledFile.Open(); err == nil {
		t.Fatal("expected spilled MultipartFile temp file to be closed/removed after handler returned")
	}

	// 2. Wrong Content-Type -> 415.
	api.Post("/reports").JSON(map[string]string{"title": "Cedar"}).Do().
		ExpectStatus(http.StatusUnsupportedMediaType)

	// 3. Per-field text max_bytes exceeded -> 422.
	ct, body = buildMultipartBody(t,
		multipartPartSpec{field: "title", body: []byte(strings.Repeat("x", 49))},
		multipartPartSpec{field: "report", filename: "cedar.txt", body: []byte("ok")},
	)
	api.Post("/reports").Body(ct, body).Do().
		ExpectStatus(http.StatusUnprocessableEntity).
		ExpectJSONPath("$.details[0].field", "title").
		ExpectJSONPath("$.details[0].rule", "max_bytes")

	// 4. Per-field file max_bytes exceeded -> 422.
	ct, body = buildMultipartBody(t,
		multipartPartSpec{field: "title", body: []byte("Cedar")},
		multipartPartSpec{field: "metadata", body: []byte(`{"trail":"cedar","rating":4}`)},
		multipartPartSpec{field: "report", filename: "cedar.txt", body: []byte(strings.Repeat("a", 129))},
	)
	api.Post("/reports").Body(ct, body).Do().
		ExpectStatus(http.StatusUnprocessableEntity).
		ExpectJSONPath("$.details[0].field", "report").
		ExpectJSONPath("$.details[0].rule", "max_bytes")

	// 5. Single file field receiving 2 files -> 422 max_count.
	ct, body = buildMultipartBody(t,
		multipartPartSpec{field: "title", body: []byte("Cedar")},
		multipartPartSpec{field: "metadata", body: []byte(`{"trail":"cedar","rating":4}`)},
		multipartPartSpec{field: "report", filename: "one.txt", body: []byte("ok")},
		multipartPartSpec{field: "report", filename: "two.txt", body: []byte("ok")},
	)
	api.Post("/reports").Body(ct, body).Do().
		ExpectStatus(http.StatusUnprocessableEntity).
		ExpectJSONPath("$.details[0].field", "report").
		ExpectJSONPath("$.details[0].rule", "max_count")

	// 6. Disallowed extension -> 422 ext.
	ct, body = buildMultipartBody(t,
		multipartPartSpec{field: "title", body: []byte("Cedar")},
		multipartPartSpec{field: "metadata", body: []byte(`{"trail":"cedar","rating":4}`)},
		multipartPartSpec{field: "report", filename: "cedar.csv", body: []byte("a,b")},
	)
	api.Post("/reports").Body(ct, body).Do().
		ExpectStatus(http.StatusUnprocessableEntity).
		ExpectJSONPath("$.details[0].field", "report").
		ExpectJSONPath("$.details[0].rule", "ext")

	// 7. Spoofed MIME caught by sniff=true -> 422 mime.
	pngHeader := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13, 'I', 'H', 'D', 'R'}
	ct, body = buildMultipartBody(t,
		multipartPartSpec{field: "title", body: []byte("Cedar")},
		multipartPartSpec{field: "metadata", body: []byte(`{"trail":"cedar","rating":4}`)},
		multipartPartSpec{field: "report", filename: "fake.txt", contentType: "text/plain", body: pngHeader},
	)
	api.Post("/reports").Body(ct, body).Do().
		ExpectStatus(http.StatusUnprocessableEntity).
		ExpectJSONPath("$.details[0].field", "report").
		ExpectJSONPath("$.details[0].rule", "mime")

	// 8. Missing required file -> 422 validation_error with clean field name "report".
	ct, body = buildMultipartBody(t,
		multipartPartSpec{field: "title", body: []byte("Cedar")},
		multipartPartSpec{field: "metadata", body: []byte(`{"trail":"cedar","rating":4}`)},
	)
	api.Post("/reports").Body(ct, body).Do().
		ExpectStatus(http.StatusUnprocessableEntity).
		ExpectJSONPath("$.details[0].field", "report").
		ExpectJSONPath("$.details[0].rule", "required")

	// 9. Unknown field rejected when RejectUnknown=true -> 400.
	ct, body = buildMultipartBody(t,
		multipartPartSpec{field: "title", body: []byte("Cedar")},
		multipartPartSpec{field: "unexpected", body: []byte("boom")},
		multipartPartSpec{field: "report", filename: "cedar.txt", body: []byte("dry")},
	)
	api.Post("/reports").Body(ct, body).Do().ExpectStatus(http.StatusBadRequest)

	// 10. Total request MaxBodyBytes exceeded -> 413.
	ct, body = buildMultipartBody(t,
		multipartPartSpec{field: "title", body: []byte("Cedar")},
		multipartPartSpec{field: "report", filename: "big.txt", body: []byte(strings.Repeat("z", 5000))},
	)
	api.Post("/reports").Body(ct, body).Do().ExpectStatus(http.StatusRequestEntityTooLarge)

	// 11. Legacy *forest.UploadedFile inside Multipart[T].
	ct, body = buildMultipartBody(t,
		multipartPartSpec{field: "note", body: []byte("ok")},
		multipartPartSpec{field: "file", filename: "note.txt", body: []byte("hello")},
	)
	api.Post("/legacy-upload").Body(ct, body).Do().
		ExpectStatus(http.StatusCreated).
		ExpectJSONPath("$.note", "ok").
		ExpectJSONPath("$.size", 5)
}

/* ───────────────────────── 4. Typed Non-JSON Responses ───────────────────────── */

type xmlReceipt struct {
	XMLName xml.Name `xml:"receipt"`
	ID      string   `xml:"id,attr" validate:"required" example:"rcpt-42"`
	Status  string   `xml:"status" validate:"required" example:"accepted"`
}

func (xmlReceipt) OpenAPIExample() any {
	return map[string]any{"id": "rcpt-42", "status": "accepted"}
}

type trackingCloser struct {
	*bytes.Reader
	closed atomic.Bool
}

func (t *trackingCloser) Close() error {
	t.closed.Store(true)
	return nil
}

func TestTypedNonJSONResponsesAndTextBinaryInputs(t *testing.T) {
	app := forest.New(nil, forest.WithOpenAPI(forest.OpenAPIConfig{Title: "Media API", Version: "1.0"}))
	r := app.Router()

	r.GET("/text", forest.HandleNoBody(func(c *forest.Ctx) (forest.TextResponse, error) {
		return forest.TextResponse{
			Body:    "hello forest",
			Headers: map[string]string{"X-Format": "plain"},
		}, nil
	}))
	r.GET("/html", forest.HandleNoBody(func(c *forest.Ctx) (forest.HTMLResponse, error) {
		return forest.HTMLResponse{Body: "<h1>Forest</h1>"}, nil
	}))
	r.GET("/bin", forest.HandleNoBody(func(c *forest.Ctx) (forest.BinaryResponse, error) {
		return forest.BinaryResponse{Data: []byte{0xde, 0xad, 0xbe, 0xef}}, nil
	}))
	var streamCloser *trackingCloser
	r.GET("/download", forest.HandleNoBody(func(c *forest.Ctx) (forest.DownloadResponse, error) {
		streamCloser = &trackingCloser{Reader: bytes.NewReader([]byte("streamed-bytes"))}
		return forest.DownloadResponse{
			Filename:    `../evil"name.bin`,
			ContentType: "application/octet-stream",
			Reader:      streamCloser,
		}, nil
	}))
	r.GET("/xml", forest.HandleNoBody(func(c *forest.Ctx) (forest.XMLResponse[xmlReceipt], error) {
		return forest.XMLResponse[xmlReceipt]{Value: xmlReceipt{ID: "rcpt-42", Status: "accepted"}}, nil
	}))
	r.POST("/accepted", forest.Handle(func(c *forest.Ctx, body forest.TextBody) (forest.JSONResponse[map[string]string], error) {
		return forest.JSONResponse[map[string]string]{
			Status:  http.StatusAccepted,
			Value:   map[string]string{"echo": body.Value},
			Headers: map[string]string{"X-Echo": "1"},
		}, nil
	}))
	r.POST("/raw", forest.Handle(func(c *forest.Ctx, body forest.BytesBody) (forest.NoContentResponse, error) {
		return forest.NoContentResponse{Headers: map[string]string{"X-Bytes": fmt.Sprintf("%d", len(body.Data))}}, nil
	}))
	r.GET("/old", forest.HandleNoBody(func(c *forest.Ctx) (forest.RedirectResponse, error) {
		return forest.RedirectResponse{Location: "/new"}, nil
	}))
	r.GET("/streamable", forest.HandleNoBody(func(c *forest.Ctx) (*forest.StreamableFile, error) {
		return forest.NewStreamableBytes([]byte("abc"), forest.WithStreamFilename("out.txt"), forest.WithStreamType("text/plain")), nil
	}))

	api := e2e.Start(t, app)

	res := api.Get("/text").Do().ExpectOK().ExpectHeader("X-Format", "plain")
	if !strings.HasPrefix(res.Headers.Get("Content-Type"), "text/plain") || string(res.Body) != "hello forest" {
		t.Fatalf("unexpected text response: ct=%q body=%q", res.Headers.Get("Content-Type"), string(res.Body))
	}

	res = api.Get("/html").Do().ExpectOK()
	if !strings.HasPrefix(res.Headers.Get("Content-Type"), "text/html") || string(res.Body) != "<h1>Forest</h1>" {
		t.Fatalf("unexpected html response: ct=%q body=%q", res.Headers.Get("Content-Type"), string(res.Body))
	}

	res = api.Get("/bin").Do().ExpectOK()
	if res.Headers.Get("Content-Type") != "application/octet-stream" || !bytes.Equal(res.Body, []byte{0xde, 0xad, 0xbe, 0xef}) {
		t.Fatalf("unexpected binary response: ct=%q len=%d", res.Headers.Get("Content-Type"), len(res.Body))
	}

	res = api.Get("/download").Do().ExpectOK()
	if res.Headers.Get("Content-Disposition") != `attachment; filename="evilname.bin"` || string(res.Body) != "streamed-bytes" {
		t.Fatalf("unexpected download response: disp=%q body=%q", res.Headers.Get("Content-Disposition"), string(res.Body))
	}
	if streamCloser == nil || !streamCloser.closed.Load() {
		t.Fatal("expected DownloadResponse streaming reader to be closed")
	}

	res = api.Get("/xml").Do().ExpectOK()
	if !strings.HasPrefix(res.Headers.Get("Content-Type"), "application/xml") || !strings.Contains(string(res.Body), `<receipt id="rcpt-42"><status>accepted</status></receipt>`) {
		t.Fatalf("unexpected xml response: ct=%q body=%q", res.Headers.Get("Content-Type"), string(res.Body))
	}

	api.Post("/accepted").Body("text/plain", []byte("ping")).Do().
		ExpectStatus(http.StatusAccepted).
		ExpectHeader("X-Echo", "1").
		ExpectJSONPath("$.echo", "ping")

	api.Post("/raw").Body("application/octet-stream", []byte{1, 2, 3}).Do().
		ExpectStatus(http.StatusNoContent).
		ExpectHeader("X-Bytes", "3")

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/old", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/new" {
		t.Fatalf("unexpected redirect: status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}

	res = api.Get("/streamable").Do().ExpectOK()
	if string(res.Body) != "abc" || res.Headers.Get("Content-Disposition") != `attachment; filename="out.txt"` {
		t.Fatalf("unexpected streamable response: disp=%q body=%q", res.Headers.Get("Content-Disposition"), string(res.Body))
	}

	// Verify OpenAPI media types & schemas for every non-JSON response.
	spec := api.Get("/openapi.json").Do().ExpectOK()
	spec.ExpectJSONPath("$.paths./text.get.responses.200.content.text/plain.schema.type", "string").
		ExpectJSONPath("$.paths./html.get.responses.200.content.text/html.schema.type", "string").
		ExpectJSONPath("$.paths./bin.get.responses.200.content.application/octet-stream.schema.format", "binary").
		ExpectJSONExists("$.paths./download.get.responses.200.headers.Content-Disposition").
		ExpectJSONPath("$.paths./xml.get.responses.200.content.application/xml.schema.$ref", "#/components/schemas/xmlReceipt.XML").
		ExpectJSONPath("$.paths./accepted.post.requestBody.content.text/plain.schema.type", "string").
		ExpectJSONPath("$.paths./raw.post.requestBody.content.application/octet-stream.schema.format", "binary").
		ExpectJSONExists("$.paths./raw.post.responses.204").
		ExpectJSONExists("$.paths./old.get.responses.302.headers.Location").
		ExpectJSONPath("$.paths./streamable.get.responses.200.content.application/octet-stream.schema.format", "binary")
}

/* ───────────────────────── 5. Actix Acceptance Test: Upload -> Download + OpenAPI ───────────────────────── */

type csvUploadMeta struct {
	Region string `json:"region" validate:"required" example:"cascades"`
}

type trailUploadForm struct {
	Title  string                `form:"title" validate:"required,min=3" limit:"max_bytes=64" example:"Cedar ridge"`
	Meta   csvUploadMeta         `form:"metadata,json" limit:"max_bytes=256"`
	Report *forest.MultipartFile `form:"report" validate:"required" limit:"max_bytes=256,mime=text/plain,ext=.txt,sniff"`
}

type exportTrailRequest struct {
	Tenant    tenantHeaderExtractor
	Project   string `path:"project" validate:"required" example:"pnw"`
	Delimiter string `query:"delimiter" default:"," example:","`
	Upload    forest.Multipart[trailUploadForm]
}

func TestEndToEndTypedUploadReturnsDownloadAndAccurateOpenAPI(t *testing.T) {
	app := forest.New(nil,
		forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:   "Trail Reports",
			Version: "1.0.0",
		}),
	)

	app.Router().POST("/projects/:project/reports/export", forest.Handle(
		func(c *forest.Ctx, req exportTrailRequest) (forest.DownloadAs[forest.MediaCSV], error) {
			raw, err := req.Upload.Value.Report.Bytes()
			if err != nil {
				return forest.DownloadAs[forest.MediaCSV]{}, err
			}
			delim := req.Delimiter
			csv := fmt.Sprintf("tenant%sproject%sregion%stitle%sbytes\n%s%s%s%s%s%s%s%s%d\n",
				delim, delim, delim, delim,
				req.Tenant.TenantID, delim, req.Project, delim, req.Upload.Value.Meta.Region, delim, req.Upload.Value.Title, delim, len(raw),
			)
			return forest.DownloadAs[forest.MediaCSV]{
				DownloadResponse: forest.DownloadResponse{
					Filename: req.Project + "-summary.csv",
					Data:     []byte(csv),
				},
			}, nil
		},
	)).Use(forest.BodyLimit(4096)).
		Pipes(forest.TrimStringsPipe()).
		Summary("Upload field report and download CSV summary").
		Response(413, "Upload exceeds size limit").
		Response(415, "Expected multipart/form-data").
		Response(422, "Validation or per-field limit failed")

	api := e2e.Start(t, app)

	// 1. Real multipart upload returns downloadable CSV response.
	ct, body := buildMultipartBody(t,
		multipartPartSpec{field: "title", body: []byte("  Cedar Ridge  ")},
		multipartPartSpec{field: "metadata", contentType: "application/json", body: []byte(`{"region":"cascades"}`)},
		multipartPartSpec{field: "report", filename: "cedar.txt", body: []byte("dry trail")},
	)
	res := api.Post("/api/projects/pnw/reports/export").
		Header("X-Tenant-ID", "acme").
		Body(ct, body).
		Do().ExpectOK()
	if res.Headers.Get("Content-Type") != "text/csv" {
		t.Fatalf("expected text/csv, got %q", res.Headers.Get("Content-Type"))
	}
	if res.Headers.Get("Content-Disposition") != `attachment; filename="pnw-summary.csv"` {
		t.Fatalf("unexpected Content-Disposition: %q", res.Headers.Get("Content-Disposition"))
	}
	wantCSV := "tenant,project,region,title,bytes\nacme,pnw,cascades,Cedar Ridge,9\n"
	if string(res.Body) != wantCSV {
		t.Fatalf("unexpected CSV:\ngot:  %q\nwant: %q", string(res.Body), wantCSV)
	}

	// 2a. Per-field file max_bytes exceeded -> 422.
	ct, body = buildMultipartBody(t,
		multipartPartSpec{field: "title", body: []byte("Cedar Ridge")},
		multipartPartSpec{field: "metadata", body: []byte(`{"region":"cascades"}`)},
		multipartPartSpec{field: "report", filename: "cedar.txt", body: []byte(strings.Repeat("x", 300))},
	)
	api.Post("/api/projects/pnw/reports/export").
		Header("X-Tenant-ID", "acme").
		Body(ct, body).
		Do().ExpectStatus(http.StatusUnprocessableEntity).
		ExpectJSONPath("$.details[0].field", "report").
		ExpectJSONPath("$.details[0].rule", "max_bytes")

	// 2b. BodyLimit middleware returns 413 Payload Too Large when total envelope exceeds 4096 bytes.
	ct, body = buildMultipartBody(t,
		multipartPartSpec{field: "padding", body: []byte(strings.Repeat("p", 4500))},
		multipartPartSpec{field: "title", body: []byte("Cedar Ridge")},
		multipartPartSpec{field: "metadata", body: []byte(`{"region":"cascades"}`)},
		multipartPartSpec{field: "report", filename: "cedar.txt", body: []byte("dry")},
	)
	api.Post("/api/projects/pnw/reports/export").
		Header("X-Tenant-ID", "acme").
		Body(ct, body).
		Do().ExpectStatus(http.StatusRequestEntityTooLarge)

	// 3. OpenAPI 3.1 contract matches the exact runtime request & response.
	const op = "$.paths./api/projects/{project}/reports/export.post"
	spec := api.Get("/openapi.json").Do().ExpectOK()
	spec.ExpectJSONPath("$.openapi", "3.1.0").
		ExpectJSONPath(op+".parameters[0].name", "X-Tenant-ID").
		ExpectJSONPath(op+".parameters[0].in", "header").
		ExpectJSONPath(op+".parameters[0].example", "acme").
		ExpectJSONPath(op+".parameters[1].name", "project").
		ExpectJSONPath(op+".parameters[1].in", "path").
		ExpectJSONPath(op+".parameters[2].name", "delimiter").
		ExpectJSONPath(op+".parameters[2].in", "query").
		ExpectJSONPath(op+".parameters[2].schema.default", ",").
		ExpectJSONPath(op+".requestBody.content.multipart/form-data.schema.$ref", "#/components/schemas/trailUploadForm.Multipart").
		ExpectJSONPath(op+".requestBody.content.multipart/form-data.encoding.metadata.contentType", "application/json").
		ExpectJSONPath(op+".requestBody.content.multipart/form-data.encoding.report.contentType", "text/plain").
		ExpectJSONPath(op+".responses.200.content.text/csv.schema.format", "binary").
		ExpectJSONExists(op+".responses.200.headers.Content-Disposition").
		ExpectJSONPath(op+".responses.413.description", "Upload exceeds size limit").
		ExpectJSONPath(op+".responses.415.description", "Expected multipart/form-data")

	var doc map[string]any
	spec.DecodeJSON(&doc)
	mpSchema := doc["components"].(map[string]any)["schemas"].(map[string]any)["trailUploadForm.Multipart"].(map[string]any)
	mpProps := mpSchema["properties"].(map[string]any)
	reportProp := mpProps["report"].(map[string]any)
	if reportProp["type"] != "string" || reportProp["format"] != "binary" || reportProp["contentMediaType"] != "text/plain" {
		t.Fatalf("unexpected report schema: %v", reportProp)
	}
	if mpProps["metadata"].(map[string]any)["$ref"] != "#/components/schemas/csvUploadMeta" {
		t.Fatalf("unexpected metadata schema: %v", mpProps["metadata"])
	}

	// 4. Interactive /docs explorer includes multipart/form-data file upload support.
	docsRes := api.Get("/docs").Do().ExpectOK()
	if !strings.Contains(string(docsRes.Body), "multipart/form-data") || !strings.Contains(string(docsRes.Body), "Send Request") {
		t.Fatal("expected /docs explorer to support multipart/form-data and retain Send Request")
	}
}

func TestOpenAPIFormMultipartAndJSONSchemasStayDistinct(t *testing.T) {
	type SharedPayload struct {
		DisplayName string `json:"displayName" form:"display_name" validate:"required"`
	}

	app := forest.New(nil, forest.WithOpenAPI(forest.OpenAPIConfig{Title: "Distinct Schemas", Version: "1.0"}))
	r := app.Router()
	r.POST("/json", forest.Handle(func(c *forest.Ctx, req SharedPayload) (SharedPayload, error) { return req, nil }))
	r.POST("/form", forest.Handle(func(c *forest.Ctx, req forest.Form[SharedPayload]) (SharedPayload, error) { return req.Value, nil }))
	r.POST("/multipart", forest.Handle(func(c *forest.Ctx, req forest.Multipart[SharedPayload]) (SharedPayload, error) { return req.Value, nil }))

	spec := app.OpenAPISpec()
	schemas := spec["components"].(map[string]any)["schemas"].(map[string]any)

	jsonSchema, ok := schemas["SharedPayload"].(map[string]any)
	if !ok {
		t.Fatalf("missing SharedPayload JSON schema: %v", schemas)
	}
	formSchema, ok := schemas["SharedPayload.Form"].(map[string]any)
	if !ok {
		t.Fatalf("missing SharedPayload.Form schema: %v", schemas)
	}
	mpSchema, ok := schemas["SharedPayload.Multipart"].(map[string]any)
	if !ok {
		t.Fatalf("missing SharedPayload.Multipart schema: %v", schemas)
	}

	if jsonSchema["properties"].(map[string]any)["displayName"] == nil {
		t.Fatalf("JSON schema was overwritten or missing displayName: %v", jsonSchema)
	}
	if formSchema["properties"].(map[string]any)["display_name"] == nil {
		t.Fatalf("Form schema missing display_name: %v", formSchema)
	}
	if mpSchema["properties"].(map[string]any)["display_name"] == nil {
		t.Fatalf("Multipart schema missing display_name: %v", mpSchema)
	}

	paths := spec["paths"].(map[string]map[string]any)
	formRef := paths["/form"]["post"].(map[string]any)["requestBody"].(map[string]any)["content"].(map[string]any)["application/x-www-form-urlencoded"].(map[string]any)["schema"].(map[string]any)["$ref"]
	if formRef != "#/components/schemas/SharedPayload.Form" {
		t.Fatalf("unexpected form $ref: %v", formRef)
	}
	mpRef := paths["/multipart"]["post"].(map[string]any)["requestBody"].(map[string]any)["content"].(map[string]any)["multipart/form-data"].(map[string]any)["schema"].(map[string]any)["$ref"]
	if mpRef != "#/components/schemas/SharedPayload.Multipart" {
		t.Fatalf("unexpected multipart $ref: %v", mpRef)
	}
}

func TestOpenAPIRecursiveAnonymousPointerEmbedding(t *testing.T) {
	type RecursiveNode struct {
		*RecursiveNode
		Name string `json:"name" validate:"required"`
	}

	app := forest.New(nil, forest.WithOpenAPI(forest.OpenAPIConfig{Title: "Recursive", Version: "1.0"}))
	app.Router().POST("/nodes", forest.Handle(func(c *forest.Ctx, req RecursiveNode) (RecursiveNode, error) {
		return req, nil
	}))

	spec := app.OpenAPISpec()
	schemas := spec["components"].(map[string]any)["schemas"].(map[string]any)
	nodeSchema, ok := schemas["RecursiveNode"].(map[string]any)
	if !ok {
		t.Fatalf("missing RecursiveNode schema: %v", schemas)
	}
	if nodeSchema["properties"].(map[string]any)["name"] == nil {
		t.Fatalf("RecursiveNode schema missing name property: %v", nodeSchema)
	}
}

func TestDownloadAsMediaTypeConsistency(t *testing.T) {
	app := forest.New(nil, forest.WithOpenAPI(forest.OpenAPIConfig{Title: "PDF API", Version: "1.0"}))
	r := app.Router()

	r.GET("/pdf-default", forest.HandleNoBody(func(c *forest.Ctx) (forest.DownloadAs[forest.MediaPDF], error) {
		return forest.DownloadAs[forest.MediaPDF]{
			DownloadResponse: forest.DownloadResponse{
				Filename: "guide.pdf",
				Data:     []byte("%PDF-1.7"),
			},
		}, nil
	}))
	r.GET("/pdf-params", forest.HandleNoBody(func(c *forest.Ctx) (forest.DownloadAs[forest.MediaPDF], error) {
		return forest.DownloadAs[forest.MediaPDF]{
			DownloadResponse: forest.DownloadResponse{
				Filename:    "guide.pdf",
				ContentType: "application/pdf; charset=binary",
				Data:        []byte("%PDF-1.7"),
			},
		}, nil
	}))
	r.GET("/pdf-conflict", forest.HandleNoBody(func(c *forest.Ctx) (forest.DownloadAs[forest.MediaPDF], error) {
		return forest.DownloadAs[forest.MediaPDF]{
			DownloadResponse: forest.DownloadResponse{
				Filename:    "guide.pdf",
				ContentType: "text/plain",
				Data:        []byte("not a pdf"),
			},
		}, nil
	}))

	api := e2e.Start(t, app)

	res := api.Get("/pdf-default").Do().ExpectOK()
	if res.Headers.Get("Content-Type") != "application/pdf" {
		t.Fatalf("expected application/pdf, got %q", res.Headers.Get("Content-Type"))
	}

	res = api.Get("/pdf-params").Do().ExpectOK()
	if res.Headers.Get("Content-Type") != "application/pdf; charset=binary" {
		t.Fatalf("expected application/pdf with params, got %q", res.Headers.Get("Content-Type"))
	}

	api.Get("/pdf-conflict").Do().ExpectStatus(http.StatusInternalServerError)

	api.Get("/openapi.json").Do().ExpectOK().
		ExpectJSONPath("$.paths./pdf-default.get.responses.200.content.application/pdf.schema.format", "binary")
}
