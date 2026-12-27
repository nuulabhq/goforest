package forest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// HiddenFilePolicy controls how StaticWithConfig handles files or directories
// whose path contains a dot-prefixed segment (such as ".env" or ".git").
type HiddenFilePolicy int

const (
	// HiddenFilesDeny hides dot-prefixed paths by returning 404 Not Found (default).
	HiddenFilesDeny HiddenFilePolicy = iota
	// HiddenFilesForbidden rejects dot-prefixed paths with 403 Forbidden.
	HiddenFilesForbidden
	// HiddenFilesAllow permits serving dot-prefixed files and directories.
	HiddenFilesAllow
)

// SPAPolicy configures single-page application history-API fallback for
// StaticWithConfig and MountStatic.
type SPAPolicy struct {
	// Index is the fallback file path relative to the filesystem root (for example "index.html").
	Index string
	// ExcludePrefixes lists URL path prefixes that must never fall back to Index
	// (for example "/api", "/webhooks", "/health"), so missing API routes still
	// produce normal API 404 responses.
	ExcludePrefixes []string
	// ExcludeFileExtensions returns 404 instead of Index when the last path segment
	// has a file extension (for example "/assets/missing.js" or "/logo.png").
	ExcludeFileExtensions bool
	// RequireHTMLAccept restricts SPA fallback to requests whose Accept header
	// permits text/html or */* (empty Accept is treated as permissive).
	RequireHTMLAccept bool
}

// StaticConfig configures safe, explicit static file serving.
// Its zero value is safe by default: directory listing is disabled, hidden
// dotfiles are denied, "index.html" is served for directories, ETags are
// generated, and HTTP byte ranges are enabled.
type StaticConfig struct {
	// MaxBufferedBytes caps the fallback copy when a file does not support
	// Seek. The default is 8 MiB. Seekable files stream without this limit.
	MaxBufferedBytes int64
	digests          *sync.Map

	// DirectoryListing explicitly enables HTML directory listings when a directory
	// has no matching index file (default false).
	DirectoryListing bool
	// HiddenFiles controls dot-prefixed path segments (default HiddenFilesDeny).
	HiddenFiles HiddenFilePolicy
	// AllowedHiddenPrefixes lists root-relative hidden prefixes permitted even when
	// HiddenFiles denies dotfiles (for example ".well-known").
	AllowedHiddenPrefixes []string
	// IndexFiles lists candidate index filenames tried inside directories
	// (default []string{"index.html"} unless DisableIndex is true).
	IndexFiles []string
	// DisableIndex disables automatic directory index resolution.
	DisableIndex bool
	// DisableDirectoryRedirect prevents 301 redirects from "/dir" to "/dir/" when
	// serving a directory index or listing.
	DisableDirectoryRedirect bool
	// DisableETag disables automatic ETag header generation.
	DisableETag bool
	// StrongETag emits strong content-hash ETags (`"..."`) instead of weak ETags (`W/"..."`).
	StrongETag bool
	// ETagFunc optionally overrides ETag computation for a served file.
	// Returning an empty string omits the ETag header.
	ETagFunc func(relPath string, info fs.FileInfo) string
	// CacheControl sets the default Cache-Control header on served files.
	CacheControl string
	// IndexCacheControl overrides Cache-Control for directory index files and SPA
	// fallback responses (for example "no-cache").
	IndexCacheControl string
	// CachePolicy dynamically computes the Cache-Control header per served file.
	// When it returns a non-empty string, it takes precedence over CacheControl
	// and IndexCacheControl.
	CachePolicy func(relPath string, info fs.FileInfo) string
	// DisableRanges disables HTTP byte-range serving and emits "Accept-Ranges: none".
	DisableRanges bool
	// SPA enables single-page application fallback for unmatched GET/HEAD routes.
	SPA *SPAPolicy
	// Headers adds extra response headers to every served file or listing.
	Headers map[string]string
	// NotFoundHandler optionally overrides the 404 response when a static path
	// cannot be served. When nil, forest.NotFound("file not found") is returned.
	NotFoundHandler HandlerFunc
}

// DefaultStaticConfig returns safe defaults for StaticWithConfig and Static.
func DefaultStaticConfig() StaticConfig {
	return StaticConfig{
		DirectoryListing: false,
		HiddenFiles:      HiddenFilesDeny,
		IndexFiles:       []string{"index.html"},
	}
}

// StaticWithConfig returns a HandlerFunc that serves files from fsys under prefix
// with explicit controls for directory listings, hidden files, index filenames,
// ETags, caching, byte ranges, and single-page application fallback.
func StaticWithConfig(prefix string, fsys fs.FS, cfg ...StaticConfig) HandlerFunc {
	opt := DefaultStaticConfig()
	if len(cfg) > 0 {
		opt = cfg[0]
		if !opt.DisableIndex && len(opt.IndexFiles) == 0 {
			opt.IndexFiles = []string{"index.html"}
		}
	}
	if opt.MaxBufferedBytes <= 0 {
		opt.MaxBufferedBytes = 8 << 20
	}
	// Only embedded files are guaranteed immutable and finite. Never retain
	// digests for arbitrary paths supplied by visitors.
	switch fsys.(type) {
	case embed.FS, *embed.FS:
		opt.digests = new(sync.Map)
	}
	normPrefix := normalizeStaticPrefix(prefix)
	allowedHidden := normalizeAllowedHiddenPrefixes(opt.AllowedHiddenPrefixes)
	var spa *SPAPolicy
	if opt.SPA != nil && strings.TrimSpace(opt.SPA.Index) != "" {
		cp := *opt.SPA
		cp.Index = cleanFSPath(cp.Index)
		cp.ExcludePrefixes = append([]string(nil), opt.SPA.ExcludePrefixes...)
		spa = &cp
	}
	var extraHeaders map[string]string
	if len(opt.Headers) > 0 {
		extraHeaders = make(map[string]string, len(opt.Headers))
		for k, v := range opt.Headers {
			extraHeaders[k] = v
		}
	}

	notFound := func(ctx *Ctx) error {
		if opt.NotFoundHandler != nil {
			return opt.NotFoundHandler(ctx)
		}
		return NotFound("file not found")
	}

	return func(ctx *Ctx) error {
		if fsys == nil {
			return notFound(ctx)
		}
		method := ctx.Method()
		if method != http.MethodGet && method != http.MethodHead {
			ctx.SetHeader("Allow", "GET, HEAD")
			return MethodNotAllowed("method %s not allowed", method)
		}

		reqPath := ctx.Path()
		if !isSafeStaticRequestPath(reqPath) {
			return Forbidden("invalid path")
		}

		rel, ok := stripStaticPrefix(reqPath, normPrefix)
		if !ok {
			return notFound(ctx)
		}

		// Apply hidden-file policy before touching the filesystem.
		if rel != "" && isDisallowedHiddenPath(rel, opt.HiddenFiles, allowedHidden) {
			if opt.HiddenFiles == HiddenFilesForbidden {
				return Forbidden("access to hidden file denied")
			}
			return notFound(ctx)
		}

		fsPath := rel
		if fsPath == "" {
			fsPath = "."
		}
		if !fs.ValidPath(fsPath) {
			return Forbidden("invalid path")
		}

		hasTrailingSlash := strings.HasSuffix(reqPath, "/")
		f, err := fsys.Open(fsPath)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				if spa != nil && shouldServeSPA(ctx, reqPath, rel, spa) {
					return serveSPAIndex(ctx, fsys, spa.Index, opt, extraHeaders, notFound)
				}
				return notFound(ctx)
			}
			if errors.Is(err, fs.ErrPermission) {
				return Forbidden("access denied")
			}
			return err
		}

		stat, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return err
		}

		if stat.IsDir() {
			return serveStaticDir(ctx, fsys, f, fsPath, reqPath, hasTrailingSlash, opt, allowedHidden, extraHeaders, notFound)
		}

		defer f.Close()
		return serveStaticFile(ctx, f, fsPath, stat, false, opt, extraHeaders)
	}
}

// MountStatic registers GET and HEAD routes on r for serving fsys at prefix
// using StaticWithConfig. For root ("/" or "") it mounts "/" and "/*filepath";
// for a non-root prefix like "/assets" it mounts "/assets" and "/assets/*filepath".
func MountStatic(r *Router, prefix string, fsys fs.FS, cfg ...StaticConfig) {
	if r == nil {
		return
	}
	handler := StaticWithConfig(prefix, fsys, cfg...)
	norm := normalizeStaticPrefix(prefix)
	if norm == "" {
		r.GET("/", handler)
		r.HEAD("/", handler)
		r.GET("/*filepath", handler)
		r.HEAD("/*filepath", handler)
		return
	}
	r.GET(norm, handler)
	r.HEAD(norm, handler)
	r.GET(norm+"/*filepath", handler)
	r.HEAD(norm+"/*filepath", handler)
}

func serveStaticDir(
	ctx *Ctx,
	fsys fs.FS,
	dirFile fs.File,
	fsPath string,
	reqPath string,
	hasTrailingSlash bool,
	opt StaticConfig,
	allowedHidden []string,
	extraHeaders map[string]string,
	notFound HandlerFunc,
) error {
	defer dirFile.Close()

	// 1. Try configured index filenames unless disabled.
	if !opt.DisableIndex {
		for _, idx := range opt.IndexFiles {
			idx = strings.TrimLeft(strings.TrimSpace(idx), "/")
			if idx == "" || strings.Contains(idx, "..") || strings.Contains(idx, "\\") {
				continue
			}
			idxPath := idx
			if fsPath != "." {
				idxPath = path.Join(fsPath, idx)
			}
			if !fs.ValidPath(idxPath) {
				continue
			}
			if isDisallowedHiddenPath(idxPath, opt.HiddenFiles, allowedHidden) {
				continue
			}
			idxFile, err := fsys.Open(idxPath)
			if err != nil {
				continue
			}
			idxStat, err := idxFile.Stat()
			if err != nil || idxStat.IsDir() {
				_ = idxFile.Close()
				continue
			}
			if !hasTrailingSlash && !opt.DisableDirectoryRedirect {
				_ = idxFile.Close()
				return redirectToDirectory(ctx, reqPath)
			}
			defer idxFile.Close()
			return serveStaticFile(ctx, idxFile, idxPath, idxStat, true, opt, extraHeaders)
		}
	}

	// 2. Explicit opt-in directory listing.
	if !opt.DirectoryListing {
		return notFound(ctx)
	}
	if !hasTrailingSlash && !opt.DisableDirectoryRedirect {
		return redirectToDirectory(ctx, reqPath)
	}
	return serveDirectoryListing(ctx, fsys, fsPath, reqPath, opt, allowedHidden, extraHeaders)
}

func serveSPAIndex(
	ctx *Ctx,
	fsys fs.FS,
	indexPath string,
	opt StaticConfig,
	extraHeaders map[string]string,
	notFound HandlerFunc,
) error {
	if indexPath == "" || !fs.ValidPath(indexPath) {
		return notFound(ctx)
	}
	f, err := fsys.Open(indexPath)
	if err != nil {
		return notFound(ctx)
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || stat.IsDir() {
		return notFound(ctx)
	}
	return serveStaticFile(ctx, f, indexPath, stat, true, opt, extraHeaders)
}

func serveStaticFile(
	ctx *Ctx,
	f fs.File,
	relPath string,
	stat fs.FileInfo,
	isIndex bool,
	opt StaticConfig,
	extraHeaders map[string]string,
) error {
	rs, err := asReadSeeker(ctx.Context(), f, opt.MaxBufferedBytes)
	if err != nil {
		return err
	}

	for k, v := range extraHeaders {
		ctx.SetHeader(k, v)
	}

	if cc := resolveStaticCacheControl(relPath, stat, isIndex, opt); cc != "" {
		ctx.SetHeader("Cache-Control", cc)
	}

	if !opt.DisableETag {
		etag, err := computeStaticETag(ctx.Context(), relPath, stat, rs, opt)
		if err != nil {
			return err
		}
		if etag != "" {
			ctx.SetHeader("ETag", etag)
		}
	}

	req := ctx.Request()
	res := ctx.Response()
	if opt.DisableRanges {
		if req.Header.Get("Range") != "" || req.Header.Get("If-Range") != "" {
			clone := req.Clone(req.Context())
			clone.Header.Del("Range")
			clone.Header.Del("If-Range")
			req = clone
		}
		res = &noRangeResponseWriter{ResponseWriter: res}
	}

	http.ServeContent(res, req, stat.Name(), stat.ModTime(), rs)
	return nil
}

type noRangeResponseWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *noRangeResponseWriter) WriteHeader(code int) {
	if !w.wrote {
		w.wrote = true
		w.ResponseWriter.Header().Set("Accept-Ranges", "none")
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *noRangeResponseWriter) Write(p []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(p)
}

func (w *noRangeResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func serveDirectoryListing(
	ctx *Ctx,
	fsys fs.FS,
	fsPath string,
	reqPath string,
	opt StaticConfig,
	allowedHidden []string,
	extraHeaders map[string]string,
) error {
	entries, err := fs.ReadDir(fsys, fsPath)
	if err != nil {
		return err
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir() != entries[j].IsDir() {
			return entries[i].IsDir()
		}
		return entries[i].Name() < entries[j].Name()
	})

	for k, v := range extraHeaders {
		ctx.SetHeader(k, v)
	}
	if opt.CacheControl != "" {
		ctx.SetHeader("Cache-Control", opt.CacheControl)
	} else {
		ctx.SetHeader("Cache-Control", "no-cache")
	}

	var b strings.Builder
	displayPath := html.EscapeString(reqPath)
	b.WriteString("<!doctype html><html><head><meta charset=\"utf-8\"><title>Index of ")
	b.WriteString(displayPath)
	b.WriteString("</title></head><body><h1>Index of ")
	b.WriteString(displayPath)
	b.WriteString("</h1><ul>")
	for _, entry := range entries {
		name := entry.Name()
		childPath := name
		if fsPath != "." {
			childPath = path.Join(fsPath, name)
		}
		if isDisallowedHiddenPath(childPath, opt.HiddenFiles, allowedHidden) {
			continue
		}
		href := (&url.URL{Path: name}).String()
		label := name
		if entry.IsDir() {
			href += "/"
			label += "/"
		}
		b.WriteString(`<li><a href="`)
		b.WriteString(html.EscapeString(href))
		b.WriteString(`">`)
		b.WriteString(html.EscapeString(label))
		b.WriteString(`</a></li>`)
	}
	b.WriteString("</ul></body></html>")

	ctx.SetHeader("Content-Type", "text/html; charset=utf-8")
	if ctx.Method() == http.MethodHead {
		ctx.SetHeader("Content-Length", strconv.Itoa(b.Len()))
		return ctx.Status(http.StatusOK)
	}
	return ctx.HTML(http.StatusOK, b.String())
}

type staticReader struct {
	ctx context.Context
	src io.Reader
}

func (r staticReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(p)
}

func asReadSeeker(ctx context.Context, f fs.File, limit int64) (io.ReadSeeker, error) {
	if rs, ok := f.(io.ReadSeeker); ok {
		return rs, nil
	}
	src := staticReader{ctx, f}
	data, err := io.ReadAll(io.LimitReader(src, limit))
	if err == nil && int64(len(data)) == limit {
		var extra [1]byte
		if n, e := io.ReadFull(src, extra[:]); n > 0 {
			return nil, fmt.Errorf("forest: non-seekable file exceeds %d byte buffer", limit)
		} else if e != io.EOF {
			return nil, e
		}
	}
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(data), nil
}

func computeStaticETag(ctx context.Context, relPath string, info fs.FileInfo, rs io.ReadSeeker, opt StaticConfig) (string, error) {
	if opt.ETagFunc != nil {
		return opt.ETagFunc(relPath, info), nil
	}
	if !opt.StrongETag && !info.ModTime().IsZero() {
		return fmt.Sprintf(`W/"%x-%x"`, info.Size(), info.ModTime().UnixNano()), nil
	}
	// Strong ETag or zero ModTime (common on embed.FS and fstest.MapFS): derive
	// a deterministic content digest and rewind the ReadSeeker.
	if opt.digests != nil {
		if tag, ok := opt.digests.Load(relPath); ok {
			return tag.(string), nil
		}
	}
	h := sha256.New()
	if _, err := io.Copy(h, staticReader{ctx, rs}); err != nil {
		return "", err
	}
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	tag := fmt.Sprintf(`"%x"`, h.Sum(nil)[:16])
	if !opt.StrongETag {
		tag = "W/" + tag
	}
	if opt.digests != nil {
		opt.digests.Store(relPath, tag)
	}
	return tag, nil
}

func resolveStaticCacheControl(relPath string, info fs.FileInfo, isIndex bool, opt StaticConfig) string {
	if opt.CachePolicy != nil {
		if cc := strings.TrimSpace(opt.CachePolicy(relPath, info)); cc != "" {
			return cc
		}
	}
	if isIndex && opt.IndexCacheControl != "" {
		return opt.IndexCacheControl
	}
	return opt.CacheControl
}

func redirectToDirectory(ctx *Ctx, reqPath string) error {
	target := "/" + strings.TrimLeft(reqPath, "/")
	if !strings.HasSuffix(target, "/") {
		target += "/"
	}
	if q := ctx.Request().URL.RawQuery; q != "" {
		target += "?" + q
	}
	return ctx.Redirect(http.StatusMovedPermanently, target)
}

func normalizeStaticPrefix(prefix string) string {
	p := strings.TrimSpace(prefix)
	if p == "" || p == "/" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return strings.TrimRight(p, "/")
}

func normalizeAllowedHiddenPrefixes(prefixes []string) []string {
	if len(prefixes) == 0 {
		return nil
	}
	out := make([]string, 0, len(prefixes))
	for _, p := range prefixes {
		c := cleanFSPath(p)
		if c != "" {
			out = append(out, c)
		}
	}
	return out
}

func cleanFSPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	cleaned := path.Clean("/" + p)
	return strings.TrimPrefix(cleaned, "/")
}

func isSafeStaticRequestPath(reqPath string) bool {
	if strings.ContainsRune(reqPath, 0) || strings.ContainsRune(reqPath, '\\') {
		return false
	}
	for _, seg := range strings.Split(reqPath, "/") {
		if seg == ".." {
			return false
		}
	}
	return true
}

func stripStaticPrefix(reqPath, normPrefix string) (string, bool) {
	var rest string
	if normPrefix == "" {
		rest = reqPath
	} else if reqPath == normPrefix {
		rest = ""
	} else if strings.HasPrefix(reqPath, normPrefix+"/") {
		rest = strings.TrimPrefix(reqPath, normPrefix)
	} else {
		return "", false
	}
	cleaned := path.Clean("/" + rest)
	if cleaned == "/" {
		return "", true
	}
	return strings.TrimPrefix(cleaned, "/"), true
}

func isDisallowedHiddenPath(rel string, policy HiddenFilePolicy, allowedPrefixes []string) bool {
	if policy == HiddenFilesAllow || rel == "" || rel == "." {
		return false
	}
	check := rel
	for _, allow := range allowedPrefixes {
		if rel == allow {
			return false
		}
		if strings.HasPrefix(rel, allow+"/") {
			check = strings.TrimPrefix(rel, allow+"/")
			break
		}
	}
	for _, seg := range strings.Split(check, "/") {
		if strings.HasPrefix(seg, ".") && seg != "" {
			return true
		}
	}
	return false
}

func shouldServeSPA(ctx *Ctx, reqPath, rel string, spa *SPAPolicy) bool {
	if spa == nil || spa.Index == "" {
		return false
	}
	for _, pfx := range spa.ExcludePrefixes {
		if pathHasSegmentPrefix(reqPath, pfx) {
			return false
		}
	}
	if spa.ExcludeFileExtensions && rel != "" && path.Ext(path.Base(rel)) != "" {
		return false
	}
	if spa.RequireHTMLAccept && !acceptsHTML(ctx.Header("Accept")) {
		return false
	}
	return true
}

func pathHasSegmentPrefix(reqPath, prefix string) bool {
	norm := normalizeStaticPrefix(prefix)
	if norm == "" {
		return true
	}
	return reqPath == norm || strings.HasPrefix(reqPath, norm+"/")
}

func acceptsHTML(accept string) bool {
	accept = strings.TrimSpace(accept)
	if accept == "" {
		return true
	}
	for _, part := range strings.Split(accept, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		media, rest, _ := strings.Cut(part, ";")
		media = strings.ToLower(strings.TrimSpace(media))
		if media != "text/html" && media != "text/*" && media != "*/*" {
			continue
		}
		q, ok := parseQuality(rest)
		if ok && q > 0 {
			return true
		}
	}
	return false
}
