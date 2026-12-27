package httpclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strings"
)

// PostForm sends an application/x-www-form-urlencoded POST request and decodes
// a typed JSON response, applying retries, interceptors, and W3C tracing.
func PostForm[Res any](ctx context.Context, c *Client, path string, form url.Values, opts ...CallOption) (*Response[Res], error) {
	return DoForm[Res](ctx, c, http.MethodPost, path, form, opts...)
}

// DoForm sends an application/x-www-form-urlencoded request with the given HTTP
// method and decodes a typed JSON response.
func DoForm[Res any](ctx context.Context, c *Client, method, path string, form url.Values, opts ...CallOption) (*Response[Res], error) {
	var encoded []byte
	if form != nil {
		encoded = []byte(form.Encode())
	}
	return doBuffered[Res](ctx, c, method, path, encoded, "application/x-www-form-urlencoded", opts...)
}

// PostFormRaw sends an application/x-www-form-urlencoded POST request and returns
// an unbuffered *RawResponse whose Body is owned by the caller.
func (c *Client) PostFormRaw(ctx context.Context, path string, form url.Values, opts ...CallOption) (*RawResponse, error) {
	var encoded string
	if form != nil {
		encoded = form.Encode()
	}
	return c.doRaw(ctx, http.MethodPost, path, strings.NewReader(encoded), "application/x-www-form-urlencoded", collectCallOptions(opts))
}

// MultipartFile describes a file part included in a MultipartForm upload.
// Provide either Data (in-memory, supports retries) or Content (streaming io.Reader,
// sent without buffering the full payload in memory).
type MultipartFile struct {
	FieldName   string
	FileName    string
	ContentType string // optional; defaults to application/octet-stream
	Data        []byte
	Content     io.Reader
}

// MultipartForm builds a multipart/form-data payload with text fields and file parts.
type MultipartForm struct {
	Fields map[string][]string
	Files  []MultipartFile
}

// NewMultipartForm constructs an empty *MultipartForm builder.
func NewMultipartForm() *MultipartForm {
	return &MultipartForm{
		Fields: make(map[string][]string),
	}
}

// SetField replaces any existing values for name with value.
func (f *MultipartForm) SetField(name, value string) *MultipartForm {
	if f.Fields == nil {
		f.Fields = make(map[string][]string)
	}
	f.Fields[name] = []string{value}
	return f
}

// AddField appends a text field value to name.
func (f *MultipartForm) AddField(name, value string) *MultipartForm {
	if f.Fields == nil {
		f.Fields = make(map[string][]string)
	}
	f.Fields[name] = append(f.Fields[name], value)
	return f
}

// AddFile appends a streaming file part read from content.
// Optional contentType overrides the default application/octet-stream MIME type.
// On interruption Forest calls Close on an active io.Closer to unblock Read.
// A reader without an interruptible Read may remain in use after cancellation.
func (f *MultipartForm) AddFile(fieldName, fileName string, content io.Reader, contentType ...string) *MultipartForm {
	ct := ""
	if len(contentType) > 0 {
		ct = contentType[0]
	}
	f.Files = append(f.Files, MultipartFile{
		FieldName:   fieldName,
		FileName:    fileName,
		ContentType: ct,
		Content:     content,
	})
	return f
}

// AddFileBytes appends an in-memory file part that can safely be replayed across retries.
func (f *MultipartForm) AddFileBytes(fieldName, fileName string, data []byte, contentType ...string) *MultipartForm {
	ct := ""
	if len(contentType) > 0 {
		ct = contentType[0]
	}
	f.Files = append(f.Files, MultipartFile{
		FieldName:   fieldName,
		FileName:    fileName,
		ContentType: ct,
		Data:        data,
	})
	return f
}

func (f *MultipartForm) hasStreamingReaders() bool {
	for _, file := range f.Files {
		if file.Content != nil {
			return true
		}
	}
	return false
}

func (f *MultipartForm) writeTo(ctx context.Context, mw *multipart.Writer) error {
	keys := make([]string, 0, len(f.Fields))
	for k := range f.Fields {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	for _, k := range keys {
		for _, v := range f.Fields[k] {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := mw.WriteField(k, v); err != nil {
				return err
			}
		}
	}

	for _, file := range f.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if file.FieldName == "" {
			return errors.New("httpclient: multipart file field name is required")
		}
		part, err := createMultipartFilePart(mw, file.FieldName, file.FileName, file.ContentType)
		if err != nil {
			return err
		}
		switch {
		case file.Content != nil:
			if err := copyPart(ctx, part, file.Content); err != nil {
				return err
			}
		case len(file.Data) > 0:
			if _, err := part.Write(file.Data); err != nil {
				return err
			}
		}
	}
	return mw.Close()
}

func copyPart(ctx context.Context, dst io.Writer, src io.Reader) error {
	if closer, ok := src.(io.Closer); ok {
		// Only interrupt a currently active part. The caller retains
		// ownership of the reader after a successful upload.
		stop := context.AfterFunc(ctx, func() { _ = closer.Close() })
		defer stop()
	}
	_, err := io.Copy(dst, &ctxReader{ctx: ctx, r: src})
	return err
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (cr *ctxReader) Read(p []byte) (int, error) {
	if err := cr.ctx.Err(); err != nil {
		return 0, err
	}
	return cr.r.Read(p)
}

var quoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, "\\\"", "\r", "", "\n", "")

func createMultipartFilePart(mw *multipart.Writer, fieldName, fileName, contentType string) (io.Writer, error) {
	if contentType == "" {
		contentType = "application/octet-stream"
	} else {
		contentType = strings.NewReplacer("\r", "", "\n", "").Replace(contentType)
	}
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`,
		quoteEscaper.Replace(fieldName),
		quoteEscaper.Replace(fileName),
	))
	h.Set("Content-Type", contentType)
	return mw.CreatePart(h)
}

// PostMultipart sends a multipart/form-data POST request and decodes a typed JSON response.
//
// When all file parts use Data ([]byte), the encoded payload is replayable across
// configured client retries. When any file part provides a streaming Content io.Reader,
// the upload streams through an io.Pipe without buffering the full payload in memory
// (single attempt; retries are not performed for non-replayable streams).
func PostMultipart[Res any](ctx context.Context, c *Client, path string, form *MultipartForm, opts ...CallOption) (*Response[Res], error) {
	if form == nil {
		return nil, errors.New("httpclient: multipart form is nil")
	}
	if !form.hasStreamingReaders() {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		if err := form.writeTo(ctx, mw); err != nil {
			return nil, fmt.Errorf("httpclient: build multipart body: %w", err)
		}
		return doBuffered[Res](ctx, c, http.MethodPost, path, buf.Bytes(), mw.FormDataContentType(), opts...)
	}

	opt := collectCallOptions(opts)
	if opt.timeout <= 0 {
		opt.timeout = c.httpClient.Timeout
	}
	resp, err := c.postMultipartStream(ctx, path, form, opt)
	if err != nil {
		return nil, err
	}
	defer resp.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return nil, &StatusError{Status: resp.Status, Body: string(raw), URL: resp.URL}
	}
	decoded, err := decodeJSONResponse[Res](raw, resp.Status, resp.URL)
	if err != nil {
		return nil, err
	}
	return &Response[Res]{
		Status:  resp.Status,
		Headers: resp.Headers,
		Data:    decoded,
		RawBody: raw,
	}, nil
}

// PostMultipartRaw sends a multipart/form-data POST request and returns an unbuffered
// *RawResponse whose Body is owned by the caller. Streaming file parts (Content io.Reader)
// are piped directly without buffering the entire upload in memory.
func (c *Client) PostMultipartRaw(ctx context.Context, path string, form *MultipartForm, opts ...CallOption) (*RawResponse, error) {
	if form == nil {
		return nil, errors.New("httpclient: multipart form is nil")
	}
	if !form.hasStreamingReaders() {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		if err := form.writeTo(ctx, mw); err != nil {
			return nil, fmt.Errorf("httpclient: build multipart body: %w", err)
		}
		return c.doRaw(ctx, http.MethodPost, path, bytes.NewReader(buf.Bytes()), mw.FormDataContentType(), collectCallOptions(opts))
	}
	return c.postMultipartStream(ctx, path, form, collectCallOptions(opts))
}

type multipartBody struct {
	*io.PipeReader
	cancel context.CancelFunc
}

func (b *multipartBody) Close() error {
	b.cancel()
	return b.PipeReader.Close()
}

func (c *Client) postMultipartStream(ctx context.Context, path string, form *MultipartForm, opt callOptions) (*RawResponse, error) {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	contentType := mw.FormDataContentType()

	// A plain io.Reader cannot be interrupted in the middle of Read. Isolate
	// the producer from the caller's mutable form so cancellation can return
	// immediately without racing a subsequent edit to the form.
	payload := MultipartForm{Fields: make(map[string][]string, len(form.Fields)), Files: slices.Clone(form.Files)}
	for k, values := range form.Fields {
		payload.Fields[k] = slices.Clone(values)
	}
	for i := range payload.Files {
		payload.Files[i].Data = bytes.Clone(payload.Files[i].Data)
	}
	writeCtx, cancelWrite := context.WithCancel(ctx)
	body := &multipartBody{PipeReader: pr, cancel: cancelWrite}
	go func() {
		defer cancelWrite()
		err := payload.writeTo(writeCtx, mw)
		_ = pw.CloseWithError(err)
	}()

	resp, err := c.doRaw(ctx, http.MethodPost, path, body, contentType, opt)
	if err != nil {
		_ = body.Close()
		return nil, err
	}
	return resp, nil
}
