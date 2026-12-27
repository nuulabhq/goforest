package forest

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const rawBodyLocalKey = "__forest_raw_body"

// RawBody middleware buffers the incoming HTTP request body (up to maxBytes, default 5MB),
// stores the exact unmodified bytes in ctx.RawBody(), and restores req.Body so downstream
// BindJSON or typed Handle[Req, Res] handlers can still decode the payload (NestJS rawBody: true).
func RawBody(maxBytes ...int64) Middleware {
	var limit int64 = 5 << 20
	if len(maxBytes) > 0 && maxBytes[0] > 0 {
		limit = maxBytes[0]
	}
	return func(next HandlerFunc) HandlerFunc {
		return func(ctx *Ctx) error {
			if ctx.Request().Body == nil || ctx.Request().Body == http.NoBody {
				return next(ctx)
			}
			limited := io.LimitReader(ctx.Request().Body, limit+1)
			raw, err := io.ReadAll(limited)
			_ = ctx.Request().Body.Close()
			if err != nil {
				return BadRequest("failed to read request body: %v", err)
			}
			if int64(len(raw)) > limit {
				return NewHTTPError(http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", fmt.Sprintf("request body exceeds %d bytes", limit))
			}
			ctx.Set(rawBodyLocalKey, raw)
			ctx.Request().Body = io.NopCloser(bytes.NewReader(raw))
			return next(ctx)
		}
	}
}

/* ───────────────────────── StreamableFile & Streaming Responses ───────────────────────── */

// StreamableFile streams an arbitrary io.Reader or byte buffer as an HTTP response
// with content type, disposition, length, and automatic io.Closer cleanup
// (NestJS StreamableFile equivalent).
type StreamableFile struct {
	Reader      io.Reader
	ContentType string
	Disposition string // e.g. `attachment; filename="report.csv"`
	Filename    string // convenience: auto-builds attachment Content-Disposition if Disposition is empty
	Length      int64  // optional Content-Length (> 0)
	Status      int    // HTTP status (default 200)
	Headers     map[string]string
}

// StreamableOption customizes a StreamableFile.
type StreamableOption func(*StreamableFile)

// WithStreamType sets the Content-Type header on a StreamableFile.
func WithStreamType(ct string) StreamableOption {
	return func(sf *StreamableFile) { sf.ContentType = ct }
}

// WithStreamFilename sets Content-Disposition: attachment; filename="..." on a StreamableFile.
func WithStreamFilename(name string) StreamableOption {
	return func(sf *StreamableFile) { sf.Filename = name }
}

// WithStreamDisposition sets a custom Content-Disposition header (e.g. "inline; filename=...").
func WithStreamDisposition(disp string) StreamableOption {
	return func(sf *StreamableFile) { sf.Disposition = disp }
}

// WithStreamLength sets Content-Length on a StreamableFile.
func WithStreamLength(n int64) StreamableOption {
	return func(sf *StreamableFile) { sf.Length = n }
}

// NewStreamableFile creates a StreamableFile from any io.Reader (auto-closed if it implements io.Closer).
func NewStreamableFile(r io.Reader, opts ...StreamableOption) *StreamableFile {
	sf := &StreamableFile{
		Reader:      r,
		ContentType: "application/octet-stream",
		Status:      http.StatusOK,
	}
	for _, opt := range opts {
		opt(sf)
	}
	return sf
}

// NewStreamableBytes creates a StreamableFile from an in-memory byte slice with Content-Length populated.
func NewStreamableBytes(data []byte, opts ...StreamableOption) *StreamableFile {
	sf := NewStreamableFile(bytes.NewReader(data), opts...)
	if sf.Length <= 0 {
		sf.Length = int64(len(data))
	}
	return sf
}

// SendStream writes a StreamableFile to the HTTP response and closes its reader if applicable.
func (c *Ctx) SendStream(sf *StreamableFile) error {
	if sf == nil || sf.Reader == nil {
		return BadRequest("streamable file has nil reader")
	}
	if closer, ok := sf.Reader.(io.Closer); ok {
		defer closer.Close()
	}
	for k, v := range sf.Headers {
		c.SetHeader(k, v)
	}
	ct := sf.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	c.SetHeader("Content-Type", ct)
	if sf.Disposition != "" {
		c.SetHeader("Content-Disposition", sf.Disposition)
	} else if sf.Filename != "" {
		safe := strings.ReplaceAll(filepath.Base(sf.Filename), `"`, "")
		c.SetHeader("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, safe))
	}
	if sf.Length > 0 {
		c.SetHeader("Content-Length", strconv.FormatInt(sf.Length, 10))
	}
	status := sf.Status
	if status == 0 {
		status = http.StatusOK
	}
	c.res.WriteHeader(status)
	_, err := io.Copy(&c.res, sf.Reader)
	return err
}

// StreamNDJSON streams newline-delimited JSON objects (application/x-ndjson) with
// per-record flushing and automatic termination if the client disconnects.
func (c *Ctx) StreamNDJSON(fn func(emit func(v any) error) error) error {
	if c.res.buffered {
		return streamingUnsupported()
	}
	flusher, _ := c.res.ResponseWriter.(http.Flusher)
	c.SetHeader("Content-Type", "application/x-ndjson; charset=utf-8")
	c.SetHeader("Cache-Control", "no-cache, no-transform")
	c.SetHeader("X-Accel-Buffering", "no")
	c.res.WriteHeader(http.StatusOK)
	if flusher != nil {
		flusher.Flush()
	}
	emit := func(v any) error {
		if err := c.Context().Err(); err != nil {
			return err
		}
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		data = append(data, '\n')
		if _, err := c.res.Write(data); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}
	return fn(emit)
}

// StreamChunks streams arbitrary byte chunks with flush-per-chunk and disconnect detection.
func (c *Ctx) StreamChunks(contentType string, fn func(write func([]byte) error) error) error {
	if c.res.buffered {
		return streamingUnsupported()
	}
	flusher, _ := c.res.ResponseWriter.(http.Flusher)
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	c.SetHeader("Content-Type", contentType)
	c.SetHeader("Cache-Control", "no-cache, no-transform")
	c.SetHeader("X-Accel-Buffering", "no")
	c.res.WriteHeader(http.StatusOK)
	if flusher != nil {
		flusher.Flush()
	}
	write := func(chunk []byte) error {
		if err := c.Context().Err(); err != nil {
			return err
		}
		if _, err := c.res.Write(chunk); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}
	return fn(write)
}

/* ───────────────────────── Signed & Expiring URLs (Laravel URL::temporarySignedRoute) ───────────────────────── */

// SignedURL appends an HMAC-SHA256 `signature` query parameter to rawURL.
func SignedURL(rawURL, secret string) (string, error) {
	return TemporarySignedURL(rawURL, secret, 0)
}

// TemporarySignedURL appends `expires` (if ttl > 0) and HMAC-SHA256 `signature`
// query parameters to rawURL (Laravel URL::temporarySignedRoute equivalent).
func TemporarySignedURL(rawURL, secret string, ttl time.Duration) (string, error) {
	if secret == "" {
		return "", errors.New("forest: signed URL secret is required")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Del("signature")
	if ttl > 0 {
		q.Set("expires", strconv.FormatInt(time.Now().Add(ttl).Unix(), 10))
	}
	u.RawQuery = q.Encode()
	sig := computeURLSignature(u, secret)
	q.Set("signature", sig)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// VerifySignedURL validates the HMAC signature (and optional expiration) on rawURL.
func VerifySignedURL(rawURL string, secrets ...string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return errors.New("forest: invalid URL")
	}
	q := u.Query()
	gotSig := q.Get("signature")
	if gotSig == "" {
		return errors.New("forest: missing URL signature")
	}
	if expStr := q.Get("expires"); expStr != "" {
		exp, err := strconv.ParseInt(expStr, 10, 64)
		if err != nil {
			return errors.New("forest: invalid URL expires parameter")
		}
		if time.Now().Unix() > exp {
			return errors.New("forest: signed URL has expired")
		}
	}
	q.Del("signature")
	u.RawQuery = q.Encode()
	gotBytes, err := hex.DecodeString(gotSig)
	if err != nil {
		return errors.New("forest: malformed URL signature")
	}
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		wantBytes, _ := hex.DecodeString(computeURLSignature(u, secret))
		if hmac.Equal(gotBytes, wantBytes) {
			return nil
		}
	}
	return errors.New("forest: invalid URL signature")
}

func computeURLSignature(u *url.URL, secret string) string {
	// Sign path + canonical sorted query string so host/proxy differences don't break verification.
	canonical := u.Path
	if u.RawQuery != "" {
		canonical += "?" + u.RawQuery
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(canonical))
	return hex.EncodeToString(mac.Sum(nil))
}

// SignedURLGuard enforces that incoming requests carry a valid, unexpired SignedURL signature
// (supports multiple secrets for zero-downtime key rotation).
func SignedURLGuard(secrets ...string) Guard {
	return GuardFunc(func(ctx *Ctx) (bool, error) {
		if err := VerifySignedURL(ctx.Request().URL.RequestURI(), secrets...); err != nil {
			return false, Forbidden("%v", err)
		}
		return true, nil
	})
}
