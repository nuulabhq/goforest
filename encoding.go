package forest

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
)

/* ───────────────────────── Pluggable Content-Encoding Adapters ───────────────────────── */

// ResponseEncoder creates a streaming response compressor for one HTTP
// Content-Encoding token (such as "br", "zstd", "gzip", or "deflate").
type ResponseEncoder interface {
	// Encoding returns the lowercase Content-Encoding token (e.g. "br", "zstd").
	Encoding() string
	// NewWriter wraps w with a streaming compressor that finalizes on Close.
	NewWriter(w io.Writer) (io.WriteCloser, error)
}

// ResponseEncoderFunc adapts a writer constructor into a ResponseEncoder.
type ResponseEncoderFunc struct {
	Name   string
	Writer func(w io.Writer) (io.WriteCloser, error)
}

// Encoding returns the normalized lowercase Content-Encoding token.
func (f ResponseEncoderFunc) Encoding() string {
	return strings.ToLower(strings.TrimSpace(f.Name))
}

// NewWriter invokes Writer to construct a streaming compressor over w.
func (f ResponseEncoderFunc) NewWriter(w io.Writer) (io.WriteCloser, error) {
	if f.Writer == nil {
		return nil, errors.New("forest: nil response encoder writer")
	}
	return f.Writer(w)
}

// RequestDecoder creates a streaming request decompressor for one HTTP
// Content-Encoding token (such as "gzip", "deflate", "br", or "zstd").
type RequestDecoder interface {
	// Encoding returns the lowercase Content-Encoding token (e.g. "gzip", "br", "zstd").
	Encoding() string
	// NewReader wraps r with a streaming decompressor that releases resources on Close.
	NewReader(r io.Reader) (io.ReadCloser, error)
}

// RequestDecoderFunc adapts a reader constructor into a RequestDecoder.
type RequestDecoderFunc struct {
	Name   string
	Reader func(r io.Reader) (io.ReadCloser, error)
}

// Encoding returns the normalized lowercase Content-Encoding token.
func (f RequestDecoderFunc) Encoding() string {
	return strings.ToLower(strings.TrimSpace(f.Name))
}

// NewReader invokes Reader to construct a streaming decompressor over r.
func (f RequestDecoderFunc) NewReader(r io.Reader) (io.ReadCloser, error) {
	if f.Reader == nil {
		return nil, errors.New("forest: nil request decoder reader")
	}
	return f.Reader(r)
}

/* ───────────────────────── RFC 9110 Accept-Encoding Negotiation ───────────────────────── */

func buildResponseEncoders(c CompressConfig) []ResponseEncoder {
	seen := make(map[string]bool, len(c.Encoders)+2)
	out := make([]ResponseEncoder, 0, len(c.Encoders)+2)
	for _, enc := range c.Encoders {
		if enc == nil {
			continue
		}
		name := strings.ToLower(strings.TrimSpace(enc.Encoding()))
		if name == "" || name == "identity" || name == "*" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, enc)
	}
	if !c.DisableDefaults {
		level := c.Level
		if !seen["gzip"] {
			seen["gzip"] = true
			out = append(out, ResponseEncoderFunc{
				Name: "gzip",
				Writer: func(w io.Writer) (io.WriteCloser, error) {
					return gzip.NewWriterLevel(w, level)
				},
			})
		}
		if !seen["deflate"] {
			seen["deflate"] = true
			out = append(out, ResponseEncoderFunc{
				Name: "deflate",
				Writer: func(w io.Writer) (io.WriteCloser, error) {
					return zlib.NewWriterLevel(w, level)
				},
			})
		}
	}
	return out
}

func negotiateResponseEncoder(header string, encoders []ResponseEncoder) ResponseEncoder {
	if header == "" || len(encoders) == 0 {
		return nil
	}
	explicit := make(map[string]float64, 4)
	wildcardQ := -1.0
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		coding, rest, _ := strings.Cut(part, ";")
		coding = strings.ToLower(strings.TrimSpace(coding))
		if coding == "" {
			continue
		}
		q, ok := parseQuality(rest)
		if !ok {
			continue
		}
		if coding == "*" {
			wildcardQ = q
		} else {
			explicit[coding] = q
		}
	}

	var best ResponseEncoder
	bestQ := 0.0
	for _, enc := range encoders {
		name := strings.ToLower(strings.TrimSpace(enc.Encoding()))
		q, ok := explicit[name]
		if !ok {
			if wildcardQ <= 0 {
				continue
			}
			q = wildcardQ
		}
		if q <= 0 {
			continue
		}
		// Strictly greater picks higher client preference; equal preserves server order.
		if q > bestQ {
			bestQ = q
			best = enc
		}
	}
	return best
}

func parseQuality(params string) (float64, bool) {
	if strings.TrimSpace(params) == "" {
		return 1.0, true
	}
	q := 1.0
	for _, param := range strings.Split(params, ";") {
		param = strings.TrimSpace(param)
		if len(param) >= 2 && (param[0] == 'q' || param[0] == 'Q') && param[1] == '=' {
			val := strings.TrimSpace(param[2:])
			parsed, err := strconv.ParseFloat(val, 64)
			if err != nil || parsed < 0 || parsed > 1 {
				return 0, false
			}
			q = parsed
		}
	}
	return q, true
}

func addVaryHeader(h http.Header, token string) {
	for _, existing := range h.Values("Vary") {
		for _, part := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return
			}
		}
	}
	h.Add("Vary", token)
}

func weakenStrongETag(h http.Header) {
	etag := strings.TrimSpace(h.Get("ETag"))
	if etag == "" || strings.HasPrefix(etag, "W/") {
		return
	}
	if strings.HasPrefix(etag, `"`) && strings.HasSuffix(etag, `"`) {
		h.Set("ETag", "W/"+etag)
	}
}

/* ───────────────────────── Bounded Opt-In Request Decompression ───────────────────────── */

const (
	defaultMaxWireBytes    int64 = 1 << 20  // 1 MiB
	defaultMaxDecodedBytes int64 = 10 << 20 // 10 MiB

	originalContentEncodingLocalKey = "__forest_original_content_encoding"
)

// DecompressConfig configures opt-in bounded request body decompression.
// Existing JSON binding paths remain unchanged unless Decompress or
// DecompressInterceptor is explicitly attached.
type DecompressConfig struct {
	// MaxWireBytes bounds the raw compressed bytes read off the wire (default 1 MiB).
	// Requests exceeding this limit fail with 413 Payload Too Large.
	MaxWireBytes int64
	// MaxDecodedBytes bounds the decompressed bytes exposed to downstream handlers
	// (default 10 MiB). Payloads expanding past this limit fail with 413 Payload Too Large.
	MaxDecodedBytes int64
	// Decoders registers optional Content-Encoding decoders (such as Brotli or Zstandard)
	// alongside or overriding built-in gzip and deflate.
	Decoders []RequestDecoder
	// DisableDefaults disables built-in gzip and deflate decoders.
	DisableDefaults bool
	// PreserveRawBody captures the unmodified wire bytes in ctx.RawBody() before
	// decompressing, so webhook signature verifiers can authenticate the original
	// payload while downstream handlers bind the decompressed body.
	// If forest.RawBody already ran before Decompress, existing ctx.RawBody() is kept.
	PreserveRawBody bool
	// MaxLayers limits stacked Content-Encoding layers (for example "deflate, gzip").
	// Defaults to 1; requests exceeding MaxLayers fail with 415 Unsupported Media Type.
	MaxLayers int
	// Skip optionally decides per-request whether to bypass decompression.
	Skip func(ctx *Ctx) bool
}

// DefaultDecompressConfig returns conservative bounded defaults for Decompress.
func DefaultDecompressConfig() DecompressConfig {
	return DecompressConfig{
		MaxWireBytes:    defaultMaxWireBytes,
		MaxDecodedBytes: defaultMaxDecodedBytes,
		MaxLayers:       1,
	}
}

// OriginalContentEncoding returns the request's original Content-Encoding header
// value recorded before Decompress or DecompressInterceptor decoded the body.
func OriginalContentEncoding(ctx *Ctx) string {
	if enc, ok := GetAs[string](ctx, originalContentEncodingLocalKey); ok {
		return enc
	}
	return ""
}

// Decompress is an opt-in middleware that decodes compressed request bodies with
// separate wire-size and decoded-size bounds. Set PreserveRawBody to retain the
// exact unmodified wire bytes in ctx.RawBody() for webhook signature verification.
func Decompress(cfg ...DecompressConfig) Middleware {
	state := compileDecompressConfig(cfg...)
	return func(next HandlerFunc) HandlerFunc {
		return func(ctx *Ctx) error {
			if err := state.apply(ctx); err != nil {
				return err
			}
			return next(ctx)
		}
	}
}

// DecompressInterceptor runs bounded request decompression after Guards and before
// handlers. Pair forest.RawBody(maxWire) + webhook.VerifyGuard(...) +
// forest.DecompressInterceptor(...) to authenticate webhook signatures over raw
// wire bytes before spending CPU on decompression.
func DecompressInterceptor(cfg ...DecompressConfig) Interceptor {
	state := compileDecompressConfig(cfg...)
	return InterceptorFunc(func(ctx *Ctx, next HandlerFunc) error {
		if err := state.apply(ctx); err != nil {
			return err
		}
		return next(ctx)
	})
}

type compiledDecompress struct {
	cfg            DecompressConfig
	decoders       map[string]RequestDecoder
	supportedNames string
}

func compileDecompressConfig(cfg ...DecompressConfig) compiledDecompress {
	c := DefaultDecompressConfig()
	if len(cfg) > 0 {
		c = cfg[0]
		if c.MaxWireBytes <= 0 {
			c.MaxWireBytes = defaultMaxWireBytes
		}
		if c.MaxDecodedBytes <= 0 {
			c.MaxDecodedBytes = defaultMaxDecodedBytes
		}
		if c.MaxLayers <= 0 {
			c.MaxLayers = 1
		}
	}

	// Reserve one byte to distinguish a body at the limit from overflow.
	c.MaxWireBytes = min(c.MaxWireBytes, math.MaxInt64-1)
	c.MaxDecodedBytes = min(c.MaxDecodedBytes, math.MaxInt64-1)
	decs := make(map[string]RequestDecoder, len(c.Decoders)+2)
	order := make([]string, 0, len(c.Decoders)+2)
	register := func(d RequestDecoder) {
		if d == nil {
			return
		}
		name := strings.ToLower(strings.TrimSpace(d.Encoding()))
		if name == "" || name == "identity" {
			return
		}
		if _, exists := decs[name]; !exists {
			order = append(order, name)
		}
		decs[name] = d
	}

	if !c.DisableDefaults {
		register(RequestDecoderFunc{
			Name: "gzip",
			Reader: func(r io.Reader) (io.ReadCloser, error) {
				return gzip.NewReader(r)
			},
		})
		register(RequestDecoderFunc{
			Name: "deflate",
			Reader: func(r io.Reader) (io.ReadCloser, error) {
				return zlib.NewReader(r)
			},
		})
	}
	for _, d := range c.Decoders {
		register(d)
	}

	return compiledDecompress{
		cfg:            c,
		decoders:       decs,
		supportedNames: strings.Join(order, ", "),
	}
}

func (d compiledDecompress) apply(ctx *Ctx) error {
	if d.cfg.Skip != nil && d.cfg.Skip(ctx) {
		return nil
	}

	rawEncHeader := strings.TrimSpace(strings.Join(ctx.headerValues("Content-Encoding"), ","))
	codings := parseContentEncodings(rawEncHeader)

	// Unencoded request: fast pass-through unless PreserveRawBody needs the wire bytes.
	if len(codings) == 0 {
		if d.cfg.PreserveRawBody && ctx.RawBody() == nil {
			req := ctx.Request()
			if req.Body == nil || req.Body == http.NoBody {
				return nil
			}
			wire, err := readBoundedWireBody(req, d.cfg.MaxWireBytes)
			if err != nil {
				return err
			}
			ctx.Set(rawBodyLocalKey, wire)
			req.Body = io.NopCloser(bytes.NewReader(wire))
			req.ContentLength = int64(len(wire))
		}
		return nil
	}

	if len(codings) > d.cfg.MaxLayers {
		if d.supportedNames != "" {
			ctx.SetHeader("Accept-Encoding", d.supportedNames)
		}
		return NewHTTPError(
			http.StatusUnsupportedMediaType,
			"UNSUPPORTED_MEDIA_TYPE",
			fmt.Sprintf("too many content-encoding layers (max %d)", d.cfg.MaxLayers),
		)
	}

	// Validate all requested encodings before reading the body.
	for _, coding := range codings {
		if _, ok := d.decoders[coding]; !ok {
			if d.supportedNames != "" {
				ctx.SetHeader("Accept-Encoding", d.supportedNames)
			}
			return NewHTTPError(
				http.StatusUnsupportedMediaType,
				"UNSUPPORTED_MEDIA_TYPE",
				fmt.Sprintf("unsupported content-encoding %q", coding),
			)
		}
	}

	req := ctx.Request()
	if req.Body == nil || req.Body == http.NoBody {
		return nil
	}

	wire, err := readBoundedWireBody(req, d.cfg.MaxWireBytes)
	if err != nil {
		return err
	}
	if d.cfg.PreserveRawBody && ctx.RawBody() == nil {
		ctx.Set(rawBodyLocalKey, wire)
	}

	// Empty wire body with Content-Encoding set: nothing to decode unless decoder rejects it.
	decoded := wire
	// Decode in reverse order of application per RFC 9110 Section 8.4.
	for i := len(codings) - 1; i >= 0; i-- {
		coding := codings[i]
		dec := d.decoders[coding]
		next, err := decodeBoundedLayer(decoded, dec, coding, d.cfg.MaxDecodedBytes)
		if err != nil {
			return err
		}
		decoded = next
	}

	ctx.Set(originalContentEncodingLocalKey, rawEncHeader)
	req.Header.Del("Content-Encoding")
	req.Body = io.NopCloser(bytes.NewReader(decoded))
	req.ContentLength = int64(len(decoded))
	return nil
}

func parseContentEncodings(header string) []string {
	if header == "" {
		return nil
	}
	var codings []string
	for _, part := range strings.Split(header, ",") {
		c := strings.ToLower(strings.TrimSpace(part))
		if c == "" || c == "identity" {
			continue
		}
		codings = append(codings, c)
	}
	return codings
}

func readBoundedWireBody(req *http.Request, maxWire int64) ([]byte, error) {
	if req.ContentLength > maxWire {
		return nil, NewHTTPError(
			http.StatusRequestEntityTooLarge,
			"PAYLOAD_TOO_LARGE",
			fmt.Sprintf("compressed request body exceeds wire limit of %d bytes", maxWire),
		)
	}
	limited := io.LimitReader(req.Body, maxWire+1)
	wire, err := io.ReadAll(limited)
	_ = req.Body.Close()
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, NewHTTPError(
				http.StatusRequestEntityTooLarge,
				"PAYLOAD_TOO_LARGE",
				fmt.Sprintf("compressed request body exceeds wire limit of %d bytes", maxWire),
			)
		}
		return nil, BadRequest("failed to read encoded request body: %v", err)
	}
	if int64(len(wire)) > maxWire {
		return nil, NewHTTPError(
			http.StatusRequestEntityTooLarge,
			"PAYLOAD_TOO_LARGE",
			fmt.Sprintf("compressed request body exceeds wire limit of %d bytes", maxWire),
		)
	}
	return wire, nil
}

func decodeBoundedLayer(src []byte, dec RequestDecoder, coding string, maxDecoded int64) ([]byte, error) {
	rc, err := dec.NewReader(bytes.NewReader(src))
	if err != nil {
		return nil, BadRequest("invalid %s request body: %v", coding, err)
	}
	defer rc.Close()

	out, err := io.ReadAll(io.LimitReader(rc, maxDecoded+1))
	if err != nil {
		if int64(len(out)) > maxDecoded {
			return nil, NewHTTPError(
				http.StatusRequestEntityTooLarge,
				"PAYLOAD_TOO_LARGE",
				fmt.Sprintf("decoded request body exceeds limit of %d bytes", maxDecoded),
			)
		}
		return nil, BadRequest("invalid %s request body: %v", coding, err)
	}
	if int64(len(out)) > maxDecoded {
		return nil, NewHTTPError(
			http.StatusRequestEntityTooLarge,
			"PAYLOAD_TOO_LARGE",
			fmt.Sprintf("decoded request body exceeds limit of %d bytes", maxDecoded),
		)
	}
	if err := rc.Close(); err != nil {
		return nil, BadRequest("invalid %s request body: %v", coding, err)
	}
	return out, nil
}
