package services

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint/api"
	"github.com/nuulabhq/goforest/storage"
)

type fileState struct {
	mu      sync.Mutex
	signed  map[digest]download
	parts   map[string]*upload
	writers chan struct{}
	closed  bool
}
type download struct {
	path    string
	expires time.Time
}

func (f *fileState) init() {
	f.signed = map[digest]download{}
	f.parts = map[string]*upload{}
	f.writers = make(chan struct{}, 4)
}
func (f *fileState) close() {
	f.mu.Lock()
	f.closed = true
	parts := f.parts
	f.parts = nil
	clear(f.signed)
	f.mu.Unlock()
	for _, u := range parts {
		u.mu.Lock()
		u.erase()
		u.mu.Unlock()
	}
}
func (s *Server) registerFiles(r *forest.Router) {
	r.PUT("/storage/:bucket/*key", s.put)
	r.GET("/storage/:bucket", s.list)
	r.GET("/storage/:bucket/*key", s.get)
	r.DELETE("/storage/:bucket/*key", s.delete)
	r.POST("/storage/sign/:bucket/*key", forest.StrictJSON(s.sign)).Use(forest.BodyLimit(4 << 10))
	r.GET("/storage-download/:ticket", s.download)
	r.POST("/storage/init/:bucket/*key", forest.StrictJSON(s.startUpload)).Use(forest.BodyLimit(4 << 10))
	r.POST("/storage/uploads/:bucket/*key", forest.StrictJSON(s.startUpload)).Use(forest.BodyLimit(4 << 10))
	r.GET("/storage/uploads/:id", s.uploadStatus)
	r.PATCH("/storage/uploads/:id", s.appendPart)
	r.DELETE("/storage/uploads/:id", s.abortUpload)
	r.POST("/storage/uploads/:id/complete", s.finishUpload)
}

// Scope directory names are independent of external account identifiers and
// cannot contain path separators. No request can change the scope.
func account(p api.Principal) string {
	x := sha256.Sum256([]byte(strconv.Itoa(len(p.TenantID)) + ":" + p.TenantID + p.ID))
	return hex.EncodeToString(x[:]) + "/"
}
func fileKey(key string) bool {
	if len(key) == 0 || len(key) > 900 || strings.Contains(key, "..") || strings.ContainsAny(key, ":\\") || strings.IndexFunc(key, unicode.IsControl) >= 0 {
		return false
	}
	for _, s := range strings.Split(key, "/") {
		if s == "" || strings.TrimSpace(s) != s || strings.HasSuffix(s, ".") || len(s) > 240 {
			return false
		}
	}
	return true
}

type object struct {
	Key         string `json:"key"`
	Size        int64  `json:"size"`
	ContentType string `json:"content_type"`
}

func (s *Server) location(c *forest.Ctx, action string) (api.Principal, string, error) {
	p, err := s.require(c)
	if err != nil {
		return p, "", err
	}
	bucket, key := c.Param("bucket"), c.Param("key")
	if action == "list" {
		key = c.Query("prefix")
	}
	if !roomName.MatchString(bucket) || strings.ContainsAny(bucket, ":.") || bucket == "uploads" || bucket == "init" || bucket == "sign" ||
		action != "list" && !fileKey(key) || action == "list" && key != "" && !fileKey(strings.TrimSuffix(key, "/")) {
		return p, "", forest.BadRequest("invalid bucket, prefix or file key")
	}
	if !s.allowedFile(c, p, action, bucket, key) {
		return p, "", forest.Forbidden("file access denied")
	}
	return p, account(p) + bucket + "/" + key, nil
}
func (s *Server) allowedFile(c *forest.Ctx, p api.Principal, action, bucket, key string) bool {
	return s.opts.AuthorizeFile == nil || s.opts.AuthorizeFile(c.Context(), p, action, bucket, key) == nil
}
func diskError(err error) error {
	if errors.Is(err, storage.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return forest.NotFound("file not found")
	}
	return forest.ServiceUnavailable("storage operation failed")
}
func (s *Server) list(c *forest.Ctx) error {
	p, prefix, err := s.location(c, "list")
	if err != nil {
		return err
	}
	bucket := c.Param("bucket")
	files, err := s.opts.Disk.List(c.Context(), prefix)
	if err != nil {
		return diskError(err)
	}
	entries := []object{}
	for _, f := range files {
		if !strings.HasPrefix(f.Path, prefix) {
			continue
		}
		key := strings.TrimPrefix(f.Path, account(p)+bucket+"/")
		if fileKey(key) && s.allowedFile(c, p, "read", bucket, key) {
			entries = append(entries, object{key, f.Size, f.ContentType})
		}
	}
	return c.OK(entries)
}
func (s *Server) put(c *forest.Ctx) error {
	_, path, err := s.location(c, "write")
	if err != nil {
		return err
	}
	return s.store(c, path, c.Param("key"), c.Header("Content-Type"), c.Request().Body)
}
func (s *Server) store(c *forest.Ctx, path, key, content string, in io.Reader) error {
	select {
	case s.files.writers <- struct{}{}:
		defer func() { <-s.files.writers }()
	default:
		return forest.TooManyRequests("upload capacity reached")
	}
	body, err := io.ReadAll(io.LimitReader(in, s.opts.MaxUploadBytes+1))
	if err != nil {
		return forest.BadRequest("truncated upload")
	}
	if int64(len(body)) > s.opts.MaxUploadBytes {
		return forest.NewHTTPError(413, "too_large", "file exceeds upload limit")
	}
	if content == "" {
		content = http.DetectContentType(body)
	}
	content, _, err = mime.ParseMediaType(content)
	if err != nil || len(content) > 200 {
		return forest.BadRequest("invalid content type")
	}
	if s.opts.ValidateFile != nil && s.opts.ValidateFile(c.Context(), key, content, body) != nil {
		return forest.UnprocessableEntity("file rejected by validator")
	}
	if err := s.opts.Disk.PutBytes(c.Context(), path, body, content); err != nil {
		return diskError(err)
	}
	return c.OK(object{key, int64(len(body)), content})
}
func (s *Server) delete(c *forest.Ctx) error {
	_, path, err := s.location(c, "delete")
	if err != nil {
		return err
	}
	if err = s.opts.Disk.Delete(c.Context(), path); err != nil {
		return diskError(err)
	}
	return c.NoContent()
}
func (s *Server) get(c *forest.Ctx) error {
	_, path, err := s.location(c, "read")
	if err != nil {
		return err
	}
	return s.sendFile(c, path)
}
func (s *Server) sendFile(c *forest.Ctx, path string) error {
	src, err := s.opts.Disk.Get(c.Context(), path)
	if err != nil {
		return diskError(err)
	}
	defer src.Close()
	c.SetHeader("Cache-Control", "private, no-store")
	c.SetHeader("Content-Security-Policy", "default-src 'none'; sandbox")
	c.SetHeader("X-Content-Type-Options", "nosniff")
	c.SetHeader("Content-Disposition", "attachment")
	if c.Query("width") != "" || c.Query("height") != "" {
		return s.resize(c, src)
	}
	return c.Stream(http.StatusOK, "application/octet-stream", src)
}

// Only decode constrained JPEG/PNG dimensions and re-encode to JPEG.
// The SDK returns this as a blob. Original object bytes remain unchanged.
func (s *Server) resize(c *forest.Ctx, src io.Reader) error {
	w, werr := c.QueryInt("width", 0)
	h, herr := c.QueryInt("height", 0)
	if werr != nil || herr != nil || w < 0 || h < 0 || w+h < 1 || w > 2048 || h > 2048 {
		return forest.BadRequest("invalid image size")
	}
	select {
	case s.files.writers <- struct{}{}:
		defer func() { <-s.files.writers }()
	default:
		return forest.TooManyRequests("image capacity reached")
	}
	raw, err := io.ReadAll(io.LimitReader(src, (16<<20)+1))
	if err != nil || len(raw) > 16<<20 {
		return forest.BadRequest("image too large")
	}
	cfg, kind, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || kind != "jpeg" && kind != "png" || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 12_000_000/cfg.Height {
		return forest.BadRequest("unsupported image")
	}
	if w == 0 {
		w = max(1, h*cfg.Width/cfg.Height)
	}
	if h == 0 {
		h = max(1, w*cfg.Height/cfg.Width)
	}
	if w > 2048 || h > 2048 {
		return forest.BadRequest("transformed image too large")
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return forest.BadRequest("invalid image")
	}
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			out.Set(x, y, img.At(x*cfg.Width/w, y*cfg.Height/h))
		}
	}
	c.SetHeader("Content-Disposition", "inline")
	c.SetHeader("Content-Type", "image/jpeg")
	return jpeg.Encode(c.Response(), out, &jpeg.Options{Quality: 88})
}

type signRequest struct {
	ExpiresIn int    `json:"expires_in"`
	Method    string `json:"method,omitempty"`
}
type putSigner interface {
	PresignedPutURL(string, time.Duration) (string, error)
}

func (s *Server) sign(c *forest.Ctx, r signRequest) (map[string]string, error) {
	if r.ExpiresIn == 0 {
		r.ExpiresIn = 300
	}
	if r.ExpiresIn < 1 || r.ExpiresIn > 3600 {
		return nil, forest.BadRequest("expiry must be 1 to 3600 seconds")
	}
	ttl := time.Duration(r.ExpiresIn) * time.Second
	action := "read"
	if r.Method == "PUT" {
		action = "write"
	} else if r.Method != "" && r.Method != "GET" {
		return nil, forest.BadRequest("invalid method")
	}
	p, path, err := s.location(c, action)
	if err != nil {
		return nil, err
	}
	if !s.allowedFile(c, p, "sign", c.Param("bucket"), c.Param("key")) {
		return nil, forest.Forbidden("signing denied")
	}
	var link string
	switch {
	case action == "write":
		signer, ok := s.opts.Disk.(putSigner)
		if !ok || !s.opts.AllowDirectUpload || s.opts.ValidateFile != nil {
			return nil, forest.Forbidden("direct uploads disabled")
		}
		link, err = signer.PresignedPutURL(path, ttl)
	case s.opts.SignDownload != nil:
		link, err = s.opts.SignDownload(c.Context(), path, ttl)
	default:
		f := &s.files
		f.mu.Lock()
		if len(f.signed) >= 4096 {
			for k, entry := range f.signed {
				if time.Now().After(entry.expires) {
					delete(f.signed, k)
				}
			}
		}
		if len(f.signed) >= 4096 {
			f.mu.Unlock()
			return nil, forest.TooManyRequests("download capacity reached")
		}
		key := token()
		f.signed[hash(key)] = download{path, time.Now().Add(ttl)}
		f.mu.Unlock()
		link = s.opts.PublicURL + "/storage-download/" + key
	}
	if err != nil {
		return nil, diskError(err)
	}
	return map[string]string{"url": link}, nil
}
func (s *Server) download(c *forest.Ctx) error {
	f := &s.files
	f.mu.Lock()
	ticket, ok := f.signed[hash(c.Param("ticket"))]
	f.mu.Unlock()
	if !ok || time.Now().After(ticket.expires) {
		return forest.NotFound("link expired")
	}
	return s.sendFile(c, ticket.path)
}
