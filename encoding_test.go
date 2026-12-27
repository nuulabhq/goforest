package forest_test

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/webhook"
)

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

func zlibBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		t.Fatalf("zlib write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zlib close: %v", err)
	}
	return buf.Bytes()
}

type noopMarkerWriter struct {
	w io.Writer
}

func (n *noopMarkerWriter) Write(p []byte) (int, error) {
	return n.w.Write(append([]byte("CUSTOM:"), p...))
}

func (n *noopMarkerWriter) Close() error { return nil }

func TestCompressNegotiationAndStreamingExclusions(t *testing.T) {
	customEnc := forest.ResponseEncoderFunc{
		Name: "x-custom",
		Writer: func(w io.Writer) (io.WriteCloser, error) {
			return &noopMarkerWriter{w: w}, nil
		},
	}

	app := forest.New(nil).Use(forest.Compress(forest.CompressConfig{
		MinSize:  32,
		Encoders: []forest.ResponseEncoder{customEnc},
	}))

	app.Router().GET("/text", func(c *forest.Ctx) error {
		c.SetHeader("ETag", `"strong-v1"`)
		return c.Text(http.StatusOK, strings.Repeat("forest-compression-check ", 20))
	})
	app.Router().GET("/ndjson", func(c *forest.Ctx) error {
		return c.StreamNDJSON(func(emit func(v any) error) error {
			for i := range 5 {
				if err := emit(map[string]any{"i": i, "msg": strings.Repeat("stream", 10)}); err != nil {
					return err
				}
			}
			return nil
		})
	})
	app.Router().GET("/chunks", func(c *forest.Ctx) error {
		return c.StreamChunks("text/plain", func(write func([]byte) error) error {
			return write([]byte(strings.Repeat("chunk-data-", 30)))
		})
	})
	app.Router().GET("/partial", func(c *forest.Ctx) error {
		c.SetHeader("Content-Range", "bytes 0-99/200")
		return c.Bytes(http.StatusPartialContent, "text/plain", bytes.Repeat([]byte("a"), 100))
	})
	app.Router().GET("/sse", func(c *forest.Ctx) error {
		return c.Bytes(http.StatusOK, "text/event-stream", []byte(strings.Repeat("data: ping\n\n", 20)))
	})

	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// Equal q-values prefer custom encoder listed first in Encoders.
	req := httptest.NewRequest(http.MethodGet, "/text", nil)
	req.Header.Set("Accept-Encoding", "gzip, x-custom")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "x-custom" {
		t.Fatalf("expected x-custom, got %q", rec.Header().Get("Content-Encoding"))
	}
	if rec.Header().Get("ETag") != `W/"strong-v1"` {
		t.Fatalf("expected weakened ETag, got %q", rec.Header().Get("ETag"))
	}
	if !strings.HasPrefix(rec.Body.String(), "CUSTOM:") {
		t.Fatalf("expected custom encoded body, got %q", rec.Body.String()[:min(16, rec.Body.Len())])
	}

	// Explicit q=0 excludes custom encoder, selecting gzip.
	req2 := httptest.NewRequest(http.MethodGet, "/text", nil)
	req2.Header.Set("Accept-Encoding", "x-custom;q=0, gzip;q=0.9, deflate;q=0.5")
	rec2 := httptest.NewRecorder()
	app.ServeHTTP(rec2, req2)
	if rec2.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip, got %q", rec2.Header().Get("Content-Encoding"))
	}

	// Wildcard respects explicit q=0 exclusion.
	req3 := httptest.NewRequest(http.MethodGet, "/text", nil)
	req3.Header.Set("Accept-Encoding", "x-custom;q=0, gzip;q=0, *;q=0.5")
	rec3 := httptest.NewRecorder()
	app.ServeHTTP(rec3, req3)
	if rec3.Header().Get("Content-Encoding") != "deflate" {
		t.Fatalf("expected deflate via wildcard, got %q", rec3.Header().Get("Content-Encoding"))
	}

	// Streaming & partial exclusions never compress.
	for _, path := range []string{"/ndjson", "/chunks", "/partial", "/sse"} {
		sReq := httptest.NewRequest(http.MethodGet, path, nil)
		sReq.Header.Set("Accept-Encoding", "gzip, deflate, x-custom")
		sRec := httptest.NewRecorder()
		app.ServeHTTP(sRec, sReq)
		if ce := sRec.Header().Get("Content-Encoding"); ce != "" {
			t.Fatalf("path %q should not be compressed, got Content-Encoding=%q", path, ce)
		}
	}
}

func TestDecompressBoundedAndWebhookRawBytes(t *testing.T) {
	type payload struct {
		Event string `json:"event" validate:"required"`
		Count int    `json:"count"`
	}

	secret := "whsec_dGVzdC13ZWJob29rLXNlY3JldC1rZXktMzJieXRlcw=="

	app := forest.New(nil)
	// Route 1: Middleware with PreserveRawBody + VerifyGuard + HandleJSON.
	app.Router().POST("/webhooks/events", forest.HandleJSON(func(c *forest.Ctx, in payload) (map[string]any, error) {
		return map[string]any{
			"event":     in.Event,
			"count":     in.Count,
			"encoding":  forest.OriginalContentEncoding(c),
			"raw_bytes": len(c.RawBody()),
		}, nil
	})).Use(forest.Decompress(forest.DecompressConfig{
		MaxWireBytes:    256,
		MaxDecodedBytes: 1024,
		PreserveRawBody: true,
	})).Guards(webhook.VerifyGuard(webhook.VerifyConfig{
		Secrets: []string{secret},
	}))

	// Route 2: Verify BEFORE decompress using RawBody + VerifyGuard + DecompressInterceptor.
	var customDecoderCalls atomic.Int32
	trackedGzip := forest.RequestDecoderFunc{
		Name: "gzip",
		Reader: func(r io.Reader) (io.ReadCloser, error) {
			customDecoderCalls.Add(1)
			return gzip.NewReader(r)
		},
	}
	app.Router().POST("/webhooks/strict", forest.HandleJSON(func(c *forest.Ctx, in payload) (map[string]any, error) {
		return map[string]any{"event": in.Event, "raw_bytes": len(c.RawBody())}, nil
	})).Use(forest.RawBody(256)).Guards(webhook.VerifyGuard(webhook.VerifyConfig{
		Secrets: []string{secret},
	})).Interceptors(forest.DecompressInterceptor(forest.DecompressConfig{
		MaxWireBytes:    256,
		MaxDecodedBytes: 1024,
		Decoders:        []forest.RequestDecoder{trackedGzip},
	}))

	// Route 3: Plain decompress (gzip & deflate) with stacked layers = 2.
	app.Router().POST("/ingest", forest.HandleJSON(func(c *forest.Ctx, in payload) (payload, error) {
		return in, nil
	})).Use(forest.Decompress(forest.DecompressConfig{
		MaxWireBytes:    256,
		MaxDecodedBytes: 512,
		MaxLayers:       2,
	}))

	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// 1. Signed compressed webhook: signature verified against exact gzip wire bytes, handler gets decoded JSON.
	rawJSON := []byte(`{"event":"order.paid","count":3}`)
	wireGzip := gzipBytes(t, rawJSON)
	ts := time.Now().Unix()
	msgID := "msg_compressed_1"
	sig := webhook.SignStandard(secret, msgID, ts, wireGzip)

	req := httptest.NewRequest(http.MethodPost, "/webhooks/events", bytes.NewReader(wireGzip))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("webhook-id", msgID)
	req.Header.Set("webhook-timestamp", strconv.FormatInt(ts, 10))
	req.Header.Set("webhook-signature", sig)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for signed gzip webhook, got %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"event":"order.paid"`) || !strings.Contains(rec.Body.String(), `"encoding":"gzip"`) {
		t.Fatalf("unexpected webhook response: %s", rec.Body.String())
	}

	// 2. Uncompressed signed webhook still works through PreserveRawBody.
	plainSig := webhook.SignStandard(secret, "msg_plain_1", ts, rawJSON)
	plainReq := httptest.NewRequest(http.MethodPost, "/webhooks/events", bytes.NewReader(rawJSON))
	plainReq.Header.Set("Content-Type", "application/json")
	plainReq.Header.Set("webhook-id", "msg_plain_1")
	plainReq.Header.Set("webhook-timestamp", strconv.FormatInt(ts, 10))
	plainReq.Header.Set("webhook-signature", plainSig)
	plainRec := httptest.NewRecorder()
	app.ServeHTTP(plainRec, plainReq)
	if plainRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 for plain webhook, got %d %s", plainRec.Code, plainRec.Body.String())
	}

	// 3. Forged signature on /webhooks/strict is rejected with 401 BEFORE DecompressInterceptor runs.
	badReq := httptest.NewRequest(http.MethodPost, "/webhooks/strict", bytes.NewReader(wireGzip))
	badReq.Header.Set("Content-Type", "application/json")
	badReq.Header.Set("Content-Encoding", "gzip")
	badReq.Header.Set("webhook-id", "msg_forged")
	badReq.Header.Set("webhook-timestamp", strconv.FormatInt(ts, 10))
	badReq.Header.Set("webhook-signature", "v1,invalid")
	badRec := httptest.NewRecorder()
	app.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for forged webhook, got %d", badRec.Code)
	}
	if customDecoderCalls.Load() != 0 {
		t.Fatalf("expected decompressor not to run on unauthenticated webhook, got %d calls", customDecoderCalls.Load())
	}

	// Valid signature on /webhooks/strict invokes DecompressInterceptor once.
	goodStrictReq := httptest.NewRequest(http.MethodPost, "/webhooks/strict", bytes.NewReader(wireGzip))
	goodStrictReq.Header.Set("Content-Type", "application/json")
	goodStrictReq.Header.Set("Content-Encoding", "gzip")
	goodStrictReq.Header.Set("webhook-id", "msg_strict_1")
	goodStrictReq.Header.Set("webhook-timestamp", strconv.FormatInt(ts, 10))
	goodStrictReq.Header.Set("webhook-signature", webhook.SignStandard(secret, "msg_strict_1", ts, wireGzip))
	goodStrictRec := httptest.NewRecorder()
	app.ServeHTTP(goodStrictRec, goodStrictReq)
	if goodStrictRec.Code != http.StatusCreated || customDecoderCalls.Load() != 1 {
		t.Fatalf("expected 201 and 1 decode call, got %d calls=%d body=%s", goodStrictRec.Code, customDecoderCalls.Load(), goodStrictRec.Body.String())
	}

	// 4. Zip bomb: small compressed wire (<256B) expanding past MaxDecodedBytes (512B) -> 413.
	bombPayload := []byte(`{"event":"` + strings.Repeat("a", 4000) + `","count":1}`)
	bombWire := gzipBytes(t, bombPayload)
	if len(bombWire) > 256 {
		t.Fatalf("test assumption failed: compressed bomb wire=%d > 256", len(bombWire))
	}
	bombReq := httptest.NewRequest(http.MethodPost, "/ingest", bytes.NewReader(bombWire))
	bombReq.Header.Set("Content-Type", "application/json")
	bombReq.Header.Set("Content-Encoding", "gzip")
	bombRec := httptest.NewRecorder()
	app.ServeHTTP(bombRec, bombReq)
	if bombRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for zip bomb exceeding decoded limit, got %d %s", bombRec.Code, bombRec.Body.String())
	}

	// 5. Wire limit exceeded -> 413.
	oversizeWire := bytes.Repeat([]byte("x"), 300)
	wireReq := httptest.NewRequest(http.MethodPost, "/ingest", bytes.NewReader(oversizeWire))
	wireReq.Header.Set("Content-Encoding", "gzip")
	wireRec := httptest.NewRecorder()
	app.ServeHTTP(wireRec, wireReq)
	if wireRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for wire overflow, got %d", wireRec.Code)
	}

	// 6. Corrupt gzip body -> 400.
	corruptReq := httptest.NewRequest(http.MethodPost, "/ingest", bytes.NewReader([]byte("not-gzip-bytes")))
	corruptReq.Header.Set("Content-Encoding", "gzip")
	corruptRec := httptest.NewRecorder()
	app.ServeHTTP(corruptRec, corruptReq)
	if corruptRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for corrupt gzip, got %d", corruptRec.Code)
	}

	// 7. Unsupported encoding -> 415 with Accept-Encoding hint.
	unsupReq := httptest.NewRequest(http.MethodPost, "/ingest", bytes.NewReader([]byte("abc")))
	unsupReq.Header.Set("Content-Encoding", "lz4")
	unsupRec := httptest.NewRecorder()
	app.ServeHTTP(unsupRec, unsupReq)
	if unsupRec.Code != http.StatusUnsupportedMediaType || !strings.Contains(unsupRec.Header().Get("Accept-Encoding"), "gzip") {
		t.Fatalf("expected 415 with Accept-Encoding hint, got %d hdr=%q", unsupRec.Code, unsupRec.Header().Get("Accept-Encoding"))
	}

	// 8. Stacked deflate + gzip decoded in reverse order.
	stacked := gzipBytes(t, zlibBytes(t, rawJSON))
	stackReq := httptest.NewRequest(http.MethodPost, "/ingest", bytes.NewReader(stacked))
	stackReq.Header.Set("Content-Type", "application/json")
	stackReq.Header.Set("Content-Encoding", "deflate, gzip")
	stackRec := httptest.NewRecorder()
	app.ServeHTTP(stackRec, stackReq)
	if stackRec.Code != http.StatusCreated || !strings.Contains(stackRec.Body.String(), `"event":"order.paid"`) {
		t.Fatalf("expected 201 for stacked deflate, gzip, got %d %s", stackRec.Code, stackRec.Body.String())
	}
}
