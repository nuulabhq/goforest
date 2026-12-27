# Accept multipart uploads

Handle a text field report as an uploaded file, or declare a typed multipart or URL-encoded form contract with per-field limits and a downloadable response. Bound the whole request, validate individual fields and files, and test the difference between a missing upload, a rejected field, and an oversized request.

## Set three limits

A hiker sends one small report as `multipart/form-data`. Choose limits before writing the endpoint. The total request includes boundaries, form fields and every attached file. The per-file limit applies to the content of each file. The count limit protects an endpoint intended for a single attachment.

[BodyLimit](/reference/forest#BodyLimit) wraps the request reader. [FileUploadConfig](/reference/forest#FileUploadConfig) controls the allowed files after multipart parsing. Use both. With only a per-file check, a client could still send many unrelated fields or attachments before the handler checks the selected file.

## Send the validated file to storage

Define a storage operation that consumes a reader and returns its own object ID. This lets a route accept user filenames for display while storage assigns its own keys. The store must read the contents before returning.

```go
package example

import (
	"context"
	"io"

	"github.com/nuulabhq/goforest"
)

type StoreReport func(context.Context, io.Reader, int64) (string, error)

func MountReports(r *forest.Router, save StoreReport) {
	r.POST("/reports", func(c *forest.Ctx) error {
		file, err := c.File("report", forest.FileUploadConfig{
			MaxSize: 2 << 20, MaxCount: 1,
			AllowedExts: []string{".txt"},
			AllowedMIME: []string{"text/plain"},
			SniffMIME:   true,
		})
		if err != nil {
			return err
		}
		src, err := file.Open()
		if err != nil {
			return err
		}
		defer src.Close()
		id, err := save(c.Context(), src, file.Size)
		if err != nil {
			return err
		}
		return c.Created(map[string]any{"id": id, "size": file.Size})
	}).Use(forest.BodyLimit(3 << 20))
}
```

Call `MountReports(app.Router(), store.SaveReport)` before serving. The two MiB file budget leaves one MiB of headroom for the multipart envelope under this route's total request cap. Add any required access guard before users submit reports.

```bash
printf 'dry' > cedar.txt
curl -i -F 'report=@cedar.txt' http://127.0.0.1:8080/reports
```

A successful write returns `201` with the generated ID and `"size":3`. The storage callback sees an open reader and a cancellation context. If it writes a partial object before returning an error, have it remove that object or keep it outside the published namespace.

The convenience method `file.SaveTo(dir)` uses the base of the submitted filename and creates the destination file. Two uploads with the same name can overwrite one another. Use a fresh destination per record when retaining the original name.

## Choose a reader

| Method | When to use it |
| --- | --- |
| [Ctx.File](/reference/forest#Ctx.File) | Validate a named field and use its first file. Specify `MaxCount: 1` to reject extras. |
| `Ctx.Files` | Read multiple attachments from one required field. |
| `Ctx.FileFields` | Give each named field its own configuration, required flag and count. |
| `Ctx.AnyFiles` | Accept files across field names. Verify that each submitted field belongs to the operation. |
| [Ctx.StreamFiles](/reference/forest#Ctx.StreamFiles) | Process file parts one at a time through a callback. |

The default per-file size limit is 10 MiB. Zero `MaxCount` permits multiple files. Extension checks ignore case and expect the leading dot. MIME checks can accept a category such as `image/*` and ignore a media type's parameters. Sniffing examines up to 512 bytes. Parse the actual file format separately before using its contents.

## Handle the file during the request

`UploadedFile.Bytes()` reads the whole file. Use `Open` and close the returned reader when you can process it incrementally. Multipart parsing may use temporary files, so persist the required contents before returning a response. Send a durable object key to a [background worker](/docs/ai-workflows-mcp/workers) when later processing might take a long time.

For a larger transfer, `StreamFiles` skips non-file parts and hands the callback a reader valid for that part. The callback must enforce any required name, count, size and format rules itself. Copy to a temporary destination and only publish a completed object after the final checks. A late failure should also remove abandoned partial data.

## Declare typed multipart uploads and URL-encoded forms

In the checkout after v0.8.0, declare a combined metadata and file upload once with `forest.Multipart[T]` or `forest.Form[T]` inside `forest.Handle`. Forest enforces per-field limits while streaming parts, runs active pipes such as `TrimStringsPipe`, validates `validate:"..."` tags and `Validatable.Validate()`, cleans up spilled temporary files when the handler returns, and generates matching OpenAPI 3.1 media types and binary schemas.

```go
// Requires Forest after v0.8.0.
package example

import (
	"fmt"

	"github.com/nuulabhq/goforest"
)

type ReportMeta struct {
	Region string `json:"region" validate:"required" example:"cascades"`
}

type ReportUpload struct {
	Title  string                `form:"title" validate:"required,min=3,max=80" limit:"max_bytes=128"`
	Meta   ReportMeta            `form:"metadata,json" limit:"max_bytes=4KiB"`
	Report *forest.MultipartFile `form:"report" validate:"required" limit:"max_bytes=2MiB,mime=text/plain,ext=.txt,sniff"`
}

func (ReportUpload) MultipartLimits() forest.MultipartLimits {
	return forest.MultipartLimits{
		MaxBodyBytes:   3 << 20,
		MaxMemoryBytes: 256 << 10,
		MaxParts:       8,
		RejectUnknown:  true,
	}
}

type ExportReportRequest struct {
	Project string                       `path:"project" validate:"required"`
	Upload  forest.Multipart[ReportUpload]
}

func MountTypedExports(r *forest.Router) {
	r.POST("/projects/:project/reports/export", forest.Handle(
		func(c *forest.Ctx, req ExportReportRequest) (forest.DownloadAs[forest.MediaCSV], error) {
			raw, err := req.Upload.Value.Report.Bytes()
			if err != nil {
				return forest.DownloadAs[forest.MediaCSV]{}, err
			}
			csv := fmt.Sprintf("project,region,title,bytes\n%s,%s,%s,%d\n",
				req.Project, req.Upload.Value.Meta.Region, req.Upload.Value.Title, len(raw))
			return forest.DownloadAs[forest.MediaCSV]{
				DownloadResponse: forest.DownloadResponse{
					Filename: req.Project + "-summary.csv",
					Data:     []byte(csv),
				},
			}, nil
		},
	)).Use(forest.BodyLimit(3 << 20)).Pipes(forest.TrimStringsPipe())
}
```

Test it with `curl` to send text fields, a JSON metadata part, and a file in one request:

```bash
printf 'dry' > cedar.txt
curl -i -F 'title=Cedar Ridge' \
  -F 'metadata={"region":"cascades"};type=application/json' \
  -F 'report=@cedar.txt' \
  http://127.0.0.1:8080/projects/pnw/reports/export
```

### Send the form from a browser

This route uses a handwritten Go handler. The Forest SDK generator reads saved blueprints. For this route, use the generated OpenAPI document or call the server with `fetch`. A browser sets the multipart boundary for you. The response is a file, so read a blob and release its URL after saving it.

```ts
export async function exportReport(file: File, signal?: AbortSignal) {
  const form = new FormData()
  form.set('title', 'Cedar Ridge')
  form.set('metadata', JSON.stringify({ region: 'cascades' }))
  form.set('report', file)
  const response = await fetch('/projects/pnw/reports/export', {
    method: 'POST', body: form, signal
  })
  if (!response.ok) throw new Error(await response.text())
  const url = URL.createObjectURL(await response.blob())
  const link = document.createElement('a')
  link.href = url
  link.download = 'pnw-summary.csv'
  link.click()
  setTimeout(() => URL.revokeObjectURL(url), 60_000)
}
```

Pass a plain-text `.txt` file from a file picker. Expect a CSV download with the project, region, title and byte count. The example uses fixed sample data. In a public export, use a CSV writer and validate fields against your spreadsheet import policy.

### Per-field limit tags and status codes

| Tag directive | Applies to | Behavior |
| --- | --- | --- |
| `max_bytes=2MiB` (`max_size=...`) | Text, JSON, and file fields | Caps each part value or file (`B`, `KB`/`KiB`, `MB`/`MiB`, `GB`/`GiB`). Exceeding returns `422` with field details. |
| `max_count=3` | Slice or repeated fields | Caps occurrences per field. Single `*MultipartFile` fields default to `1`. Exceeding returns `422`. |
| `mime=image/png\|image/jpeg` | File fields | Checks the media type (supports wildcards such as `image/*`). Disallowed types return `422`. |
| `ext=.txt\|.pdf` | File fields | Case-insensitive extension check with leading dot. Disallowed extensions return `422`. |
| `sniff` | File fields | Sniffs the first 512 bytes with `http.DetectContentType` instead of trusting the part header. |

Use `forest.Form[T]` (and optional `FormConfigurer`) for `application/x-www-form-urlencoded` bodies with the same `form:"..."`, `default:"..."`, `validate:"..."`, and `limit:"..."` tags. Wrong `Content-Type` headers return `415 Unsupported Media Type`, whole-body caps (`BodyLimit` or `MaxBodyBytes`) return `413 Payload Too Large`, malformed syntax returns `400 Bad Request`, and per-field limits or validation rules return `422 Unprocessable Entity` with structured `details`.

The checkout rejects repeated scalar fields with `422`. Use a slice for multi-value fields. The standalone `JSONBody[T]` extractor limits input to 1 MiB. When using legacy `*UploadedFile` bindings, the multipart parser can spill to disk within the overall request limit before validating individual parts. Prefer `*MultipartFile` for streaming per-part limits.

Each typed request allows **at most one body consumer** (an explicit `BodyExtractor` such as `Form[T]`, `Multipart[T]`, `JSONBody[T]`, `TextBody`, `BytesBody`, or implicit JSON fields). Mixing two body consumers in the same request struct—or leaving an anonymous embedded `RequestExtractor` alongside sibling fields—panics at route registration time. Give reusable extractors a field name (for example `Tenant TenantHeader`) when composing them with path, query, header, cookie, or body fields.

## Diagnose an unexpected rejection

A hand-built request with a missing boundary causes a parsing failure. Test with `curl -F 'report=@cedar.txt'` so the client chooses a boundary. Check available temporary space if small files work and larger ones fail. When the total body reader hits its limit during parsing, this handler can return `400` from the multipart parser. Verify the actual status before documenting a blanket `413` response.

Run `go test . -run TestUploadsStreamingSSEViewsSerializationAndRawBody` in the checkout. [The document vault](/examples/12_doc_vault) is a larger service to study alongside this small test.

## Test a real multipart body

Save as `upload_test.go` and run `go test -v upload_test.go`. This example uses Go's multipart writer to generate a matching boundary and Content-Type header. The application reads only the validated file metadata.

```go
package example_test

import (
	"bytes"
	"io"
	"mime/multipart"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
)

func TestFieldReport(t *testing.T) {
	app := forest.New(nil)
	app.Router().POST("/reports", func(c *forest.Ctx) error {
		file, err := c.File("report", forest.FileUploadConfig{
			MaxSize: 128, MaxCount: 1, SniffMIME: true,
			AllowedMIME: []string{"text/plain"},
			AllowedExts: []string{".txt"},
		})
		if err != nil {
			return err
		}
		return c.OK(map[string]any{"name": file.Filename, "size": file.Size})
	}).Use(forest.BodyLimit(4096))
	api := e2e.Start(t, app)

	send := func(field, name, body string) *e2e.Response {
		t.Helper()
		var buf bytes.Buffer
		form := multipart.NewWriter(&buf)
		part, err := form.CreateFormFile(field, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(part, body); err != nil {
			t.Fatal(err)
		}
		if err := form.Close(); err != nil {
			t.Fatal(err)
		}
		return api.Post("/reports").Body(form.FormDataContentType(), buf.Bytes()).Do()
	}
	send("report", "cedar.txt", "dry").ExpectOK().ExpectJSONPath("$.size", 3)
	send("other", "cedar.txt", "dry").ExpectStatus(400)
	send("report", "cedar.csv", "dry").ExpectStatus(422)
	send("report", "cedar.txt", strings.Repeat("a", 129)).ExpectStatus(422)
}
```

The first response reports three bytes. The handler explicitly uses `c.OK`, so success is `200` even though this is a POST. An absent field causes `400`. A file over the configured size or with a disallowed extension causes `422`. The multipart writer's default file content type is generic. `SniffMIME` lets Forest inspect the actual bytes to recognize plain text.

Try sending exactly 128 ASCII characters as the file body. The file should pass. A second file with the same field name should fail the count check even if each file fits separately.
