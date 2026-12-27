package zstd_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kzstd "github.com/klauspost/compress/zstd"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/codec/brotli"
	"github.com/nuulabhq/goforest/codec/zstd"
)

func zstdCompress(t *testing.T, src []byte) []byte {
	t.Helper()
	enc, err := kzstd.NewWriter(nil, kzstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatalf("zstd.NewWriter: %v", err)
	}
	defer enc.Close()
	return enc.EncodeAll(src, nil)
}

func TestZstdResponseNegotiationWithBrotliAndDefaults(t *testing.T) {
	app := forest.New(nil).Use(forest.Compress(forest.CompressConfig{
		MinSize:  64,
		Encoders: []forest.ResponseEncoder{zstd.Encoder(), brotli.Encoder()},
	}))

	payload := strings.Repeat("forest-zstd-response-payload ", 40)
	app.Router().GET("/data", func(c *forest.Ctx) error {
		return c.Text(http.StatusOK, payload)
	})
	app.Router().GET("/chunks", func(c *forest.Ctx) error {
		return c.StreamChunks("text/plain", func(write func([]byte) error) error {
			return write([]byte(payload))
		})
	})
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// Equal q-values pick zstd (listed first in Encoders).
	req := httptest.NewRequest(http.MethodGet, "/data", nil)
	req.Header.Set("Accept-Encoding", "gzip, br, zstd")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "zstd" {
		t.Fatalf("expected 200 zstd, got %d ce=%q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	dec, err := kzstd.NewReader(bytes.NewReader(rec.Body.Bytes()), kzstd.WithDecoderConcurrency(1))
	if err != nil {
		t.Fatalf("zstd.NewReader: %v", err)
	}
	decoded, err := io.ReadAll(dec)
	dec.Close()
	if err != nil {
		t.Fatalf("zstd read: %v", err)
	}
	if string(decoded) != payload {
		t.Fatalf("decoded mismatch: got len=%d want len=%d", len(decoded), len(payload))
	}

	// Client explicitly preferring br over zstd gets br.
	brReq := httptest.NewRequest(http.MethodGet, "/data", nil)
	brReq.Header.Set("Accept-Encoding", "br;q=1.0, zstd;q=0.7")
	brRec := httptest.NewRecorder()
	app.ServeHTTP(brRec, brReq)
	if brRec.Header().Get("Content-Encoding") != "br" {
		t.Fatalf("expected br when client q is higher, got %q", brRec.Header().Get("Content-Encoding"))
	}

	// Client excluding zstd and br falls back to built-in gzip.
	gzReq := httptest.NewRequest(http.MethodGet, "/data", nil)
	gzReq.Header.Set("Accept-Encoding", "zstd;q=0, br;q=0, gzip")
	gzRec := httptest.NewRecorder()
	app.ServeHTTP(gzRec, gzReq)
	if gzRec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip fallback, got %q", gzRec.Header().Get("Content-Encoding"))
	}

	// Chunked streaming response stays uncompressed.
	chunkReq := httptest.NewRequest(http.MethodGet, "/chunks", nil)
	chunkReq.Header.Set("Accept-Encoding", "zstd")
	chunkRec := httptest.NewRecorder()
	app.ServeHTTP(chunkRec, chunkReq)
	if ce := chunkRec.Header().Get("Content-Encoding"); ce != "" {
		t.Fatalf("expected chunked stream uncompressed, got %q", ce)
	}
}

func TestZstdRequestDecompressionBounded(t *testing.T) {
	type doc struct {
		Name string `json:"name" validate:"required"`
	}

	app := forest.New(nil)
	app.Router().POST("/items", forest.HandleJSON(func(c *forest.Ctx, in doc) (map[string]any, error) {
		return map[string]any{
			"name":      in.Name,
			"encoding":  forest.OriginalContentEncoding(c),
			"raw_bytes": len(c.RawBody()),
		}, nil
	})).Use(forest.Decompress(forest.DecompressConfig{
		MaxWireBytes:    512,
		MaxDecodedBytes: 1024,
		PreserveRawBody: true,
		Decoders:        []forest.RequestDecoder{zstd.Decoder()},
	}))
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	raw := []byte(`{"name":"Cascade Peak"}`)
	wire := zstdCompress(t, raw)

	req := httptest.NewRequest(http.MethodPost, "/items", bytes.NewReader(wire))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "zstd")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"name":"Cascade Peak"`) || !strings.Contains(rec.Body.String(), `"encoding":"zstd"`) {
		t.Fatalf("unexpected zstd decode response: %d %s", rec.Code, rec.Body.String())
	}

	// Decoded limit overflow -> 413.
	big := []byte(`{"name":"` + strings.Repeat("z", 4096) + `"}`)
	bigWire := zstdCompress(t, big)
	if len(bigWire) > 512 {
		t.Fatalf("expected compressed payload <= 512 bytes, got %d", len(bigWire))
	}
	bombReq := httptest.NewRequest(http.MethodPost, "/items", bytes.NewReader(bigWire))
	bombReq.Header.Set("Content-Type", "application/json")
	bombReq.Header.Set("Content-Encoding", "zstd")
	bombRec := httptest.NewRecorder()
	app.ServeHTTP(bombRec, bombReq)
	if bombRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for zstd decoded overflow, got %d %s", bombRec.Code, bombRec.Body.String())
	}
}

func TestRequestWindowBudget(t *testing.T) {
	// A valid empty streaming frame with a 16 MiB window. Its zero-length
	// output alone cannot tell the middleware how much memory to reserve.
	frame := []byte{0x28, 0xb5, 0x2f, 0xfd, 0, 14 << 3, 1, 0, 0}
	for _, tc := range []struct {
		name  string
		limit []kzstd.DOption
		allow bool
	}{
		{"default", nil, false}, {"larger explicit window", []kzstd.DOption{kzstd.WithDecoderMaxWindow(16 << 20)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dec, err := zstd.Decoder(tc.limit...).NewReader(bytes.NewReader(frame))
			if err == nil {
				defer dec.Close()
				_, err = io.ReadAll(dec)
			}
			if (err == nil) != tc.allow {
				t.Fatalf("allow = %t, got %v", tc.allow, err)
			}
		})
	}
}
