package brotli_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	brrr "github.com/molecule-man/go-brrr"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/codec/brotli"
)

func TestBrotliResponseNegotiationAndStreamingExclusion(t *testing.T) {
	app := forest.New(nil).Use(forest.Compress(forest.CompressConfig{
		MinSize:  64,
		Encoders: []forest.ResponseEncoder{brotli.Encoder()},
	}))

	payload := strings.Repeat("forest-brotli-response-payload ", 40)
	app.Router().GET("/data", func(c *forest.Ctx) error {
		return c.Text(http.StatusOK, payload)
	})
	app.Router().GET("/stream", func(c *forest.Ctx) error {
		return c.StreamNDJSON(func(emit func(v any) error) error {
			return emit(map[string]string{"msg": payload})
		})
	})
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// Negotiates br over gzip when client accepts both equally.
	req := httptest.NewRequest(http.MethodGet, "/data", nil)
	req.Header.Set("Accept-Encoding", "gzip, deflate, br")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "br" {
		t.Fatalf("expected 200 br, got %d ce=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	if !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("expected Vary: Accept-Encoding, got %q", rec.Header().Get("Vary"))
	}
	decoded, err := brrr.Decompress(rec.Body.Bytes())
	if err != nil {
		t.Fatalf("brotli decompress: %v", err)
	}
	if string(decoded) != payload {
		t.Fatalf("decoded mismatch: got len=%d want len=%d", len(decoded), len(payload))
	}

	// Falls back to gzip when client prefers gzip via q-values.
	gzipReq := httptest.NewRequest(http.MethodGet, "/data", nil)
	gzipReq.Header.Set("Accept-Encoding", "gzip;q=1.0, br;q=0.5")
	gzipRec := httptest.NewRecorder()
	app.ServeHTTP(gzipRec, gzipReq)
	if gzipRec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip by q-value, got %q", gzipRec.Header().Get("Content-Encoding"))
	}

	// Streaming responses remain excluded.
	streamReq := httptest.NewRequest(http.MethodGet, "/stream", nil)
	streamReq.Header.Set("Accept-Encoding", "br")
	streamRec := httptest.NewRecorder()
	app.ServeHTTP(streamRec, streamReq)
	if ce := streamRec.Header().Get("Content-Encoding"); ce != "" {
		t.Fatalf("expected NDJSON stream uncompressed, got %q", ce)
	}
}

func TestBrotliRequestDecompressionBounded(t *testing.T) {
	type doc struct {
		Title string `json:"title" validate:"required"`
	}

	app := forest.New(nil)
	app.Router().POST("/docs", forest.HandleJSON(func(c *forest.Ctx, in doc) (map[string]any, error) {
		return map[string]any{
			"title":     in.Title,
			"encoding":  forest.OriginalContentEncoding(c),
			"raw_bytes": len(c.RawBody()),
		}, nil
	})).Use(forest.Decompress(forest.DecompressConfig{
		MaxWireBytes:    512,
		MaxDecodedBytes: 1024,
		PreserveRawBody: true,
		Decoders:        []forest.RequestDecoder{brotli.Decoder()},
	}))
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	raw := []byte(`{"title":"Redwood Trail"}`)
	compressed, err := brrr.Compress(raw, 4)
	if err != nil {
		t.Fatalf("brrr.Compress: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/docs", bytes.NewReader(compressed))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "br")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"title":"Redwood Trail"`) || !strings.Contains(rec.Body.String(), `"encoding":"br"`) {
		t.Fatalf("unexpected brotli decode response: %d %s", rec.Code, rec.Body.String())
	}

	// Oversized decoded brotli payload rejected with 413.
	bigJSON := []byte(`{"title":"` + strings.Repeat("x", 4096) + `"}`)
	bigWire, err := brrr.Compress(bigJSON, 6)
	if err != nil {
		t.Fatalf("brrr.Compress big: %v", err)
	}
	if len(bigWire) > 512 {
		t.Fatalf("expected compressed bomb <= 512 bytes, got %d", len(bigWire))
	}
	bombReq := httptest.NewRequest(http.MethodPost, "/docs", bytes.NewReader(bigWire))
	bombReq.Header.Set("Content-Type", "application/json")
	bombReq.Header.Set("Content-Encoding", "br")
	bombRec := httptest.NewRecorder()
	app.ServeHTTP(bombRec, bombReq)
	if bombRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for brotli decoded overflow, got %d %s", bombRec.Code, bombRec.Body.String())
	}

	// Verify Decoder ReadCloser supports double-close cleanly.
	rc, err := brotli.Decoder().NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatalf("NewReader: %v", err)
	}
	out, err := io.ReadAll(rc)
	if err != nil || !bytes.Equal(out, raw) {
		t.Fatalf("read failed: err=%v out=%q", err, string(out))
	}
	if err := rc.Close(); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := rc.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}
