package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/e2e"
)

func jsonStr(t *testing.T, resp *e2e.Response, path string) string {
	t.Helper()
	var root any
	resp.DecodeJSON(&root)
	v, ok := e2e.EvalJSONPath(root, path)
	if !ok || v == nil {
		t.Fatalf("JSONPath %q not found in %s", path, string(resp.Body))
	}
	if f, ok := v.(float64); ok {
		return fmt.Sprintf("%.0f", f)
	}
	return fmt.Sprint(v)
}

// Minimal valid PNG magic bytes + IHDR header (sniffed as image/png by http.DetectContentType).
var minimalPNG = []byte{
	0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A,
	0x00, 0x00, 0x00, 0x0D, 'I', 'H', 'D', 'R',
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53, 0xDE,
}

func TestCedarStayE2E(t *testing.T) {
	cs, err := NewCedarStayApp(t.Context(), AppConfig{
		SQLiteDSN:  fmt.Sprintf("file:cs_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		StorageDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewCedarStayApp: %v", err)
	}
	defer cs.Close(t.Context())

	suite := e2e.Start(t, cs.App)

	// 1. Create listing
	lRes := suite.Post("/api/v1/listings").JSON(map[string]any{
		"title":         "Cedar Creek A-Frame Cabin",
		"location":      "Bend, OR",
		"nightly_cents": 24000,
		"instant_book":  true,
	}).Do().ExpectCreated()
	listingID := jsonStr(t, lRes, "$.id")
	var listingIDInt int64
	_, _ = fmt.Sscanf(listingID, "%d", &listingIDInt)

	// 2. Upload cover photo via FileFields + SniffMIME: reject spoofed HTML, accept real PNG + gallery text note
	uploadPhotos := func(coverName, claimedCT string, coverBytes []byte, galleryBytes []byte) *http.Response {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		hdr := make(textproto.MIMEHeader)
		hdr.Set("Content-Disposition", fmt.Sprintf(`form-data; name="cover"; filename="%s"`, coverName))
		hdr.Set("Content-Type", claimedCT)
		pw, _ := mw.CreatePart(hdr)
		_, _ = pw.Write(coverBytes)

		if len(galleryBytes) > 0 {
			gh := make(textproto.MIMEHeader)
			gh.Set("Content-Disposition", `form-data; name="gallery"; filename="caption.txt"`)
			gh.Set("Content-Type", "application/octet-stream")
			gw, _ := mw.CreatePart(gh)
			_, _ = gw.Write(galleryBytes)
		}
		_ = mw.Close()

		req, _ := http.NewRequest(http.MethodPost, suite.BaseURL()+"/api/v1/listings/"+listingID+"/photos", &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("upload HTTP err: %v", err)
		}
		return resp
	}

	// Spoofed HTML claiming to be image/png must be rejected with 422
	spoof := uploadPhotos("evil.png", "image/png", []byte("<html><script>alert(1)</script></html>"), nil)
	_ = spoof.Body.Close()
	if spoof.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 rejecting spoofed MIME upload, got %d", spoof.StatusCode)
	}

	// Valid PNG cover + plain-text gallery caption must succeed and persist on LocalDisk
	okUp := uploadPhotos("cabin.png", "application/octet-stream", minimalPNG, []byte("Sunset view over cedar deck"))
	upBody, _ := io.ReadAll(okUp.Body)
	_ = okUp.Body.Close()
	if okUp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 for valid PNG upload, got %d: %s", okUp.StatusCode, string(upBody))
	}
	var upOut map[string]any
	_ = json.Unmarshal(upBody, &upOut)
	coverKey, _ := upOut["cover_key"].(string)
	if exists, err := cs.Disk.Exists(t.Context(), coverKey); err != nil || !exists {
		t.Fatalf("expected cover %q to exist on LocalDisk (exists=%v err=%v)", coverKey, exists, err)
	}

	// 3. Create pending booking + verify HMAC signed confirmation link
	bk1Res := suite.Post("/api/v1/bookings").JSON(map[string]any{
		"listing_id":  listingIDInt,
		"guest_email": "guest1@cedarstay.io",
		"check_in":    "2026-07-10",
		"check_out":   "2026-07-14",
	}).Do().ExpectCreated()
	bk1ID := jsonStr(t, bk1Res, "$.booking.id")
	confirmURL := jsonStr(t, bk1Res, "$.confirm_url")
	bk1Res.ExpectJSONPath("$.booking.status", "pending")
	bk1Res.ExpectJSONPath("$.booking.total_cents", float64(96000)) // 4 nights * 24000

	// 4. Overlapping booking rejected with 409 Conflict!
	suite.Post("/api/v1/bookings").JSON(map[string]any{
		"listing_id":  listingIDInt,
		"guest_email": "guest2@cedarstay.io",
		"check_in":    "2026-07-12",
		"check_out":   "2026-07-16",
	}).Do().ExpectStatus(409)

	// Confirm booking 1 via HMAC signed URL (and reject tampered URL with 403)
	suite.Get(confirmURL + "tampered").Do().ExpectStatus(403)
	suite.Get(confirmURL).Do().ExpectOK().ExpectJSONPath("$.status", "confirmed")

	suite.Get("/api/v1/bookings/" + bk1ID).Do().ExpectOK().ExpectJSONPath("$.status", "confirmed")

	// 5. Feature flag `instant-book` blocks endpoint (404) until enabled!
	suite.Post("/api/v1/listings/" + listingID + "/instant-book").JSON(map[string]any{
		"guest_email": "vip@cedarstay.io",
		"check_in":    "2026-07-20",
		"check_out":   "2026-07-22",
	}).Do().ExpectStatus(404)

	if err := cs.Flags.SetEnabled(t.Context(), "instant-book", true); err != nil {
		t.Fatalf("SetEnabled instant-book: %v", err)
	}
	suite.Post("/api/v1/listings/" + listingID + "/instant-book").JSON(map[string]any{
		"guest_email": "vip@cedarstay.io",
		"check_in":    "2026-07-20",
		"check_out":   "2026-07-22",
	}).Do().ExpectCreated().ExpectJSONPath("$.status", "confirmed")

	// 6. Create stale pending booking (already past hold TTL), trigger schedule job via RunNow -> expires!
	staleRes := suite.Post("/api/v1/bookings").JSON(map[string]any{
		"listing_id":       listingIDInt,
		"guest_email":      "slowpoke@cedarstay.io",
		"check_in":         "2026-08-01",
		"check_out":        "2026-08-03",
		"hold_ttl_seconds": -10, // already expired hold
	}).Do().ExpectCreated()
	staleID := jsonStr(t, staleRes, "$.booking.id")
	staleRes.ExpectJSONPath("$.booking.status", "pending")

	if err := cs.Scheduler.RunNow(t.Context(), ExpireBookingsJobName); err != nil {
		t.Fatalf("Scheduler.RunNow(%s): %v", ExpireBookingsJobName, err)
	}
	if cs.ExpiredCount.Load() < 1 {
		t.Fatalf("expected at least 1 expired booking, got %d", cs.ExpiredCount.Load())
	}

	suite.Get("/api/v1/bookings/" + staleID).Do().ExpectOK().ExpectJSONPath("$.status", "expired")

	// Once expired, those dates can now be booked again!
	suite.Post("/api/v1/bookings").JSON(map[string]any{
		"listing_id":  listingIDInt,
		"guest_email": "fresh@cedarstay.io",
		"check_in":    "2026-08-01",
		"check_out":   "2026-08-03",
	}).Do().ExpectCreated().ExpectJSONPath("$.booking.status", "pending")
}

func BenchmarkCedarStayBookingOverlapCheck(b *testing.B) {
	cs, err := NewCedarStayApp(b.Context(), AppConfig{
		SQLiteDSN:  fmt.Sprintf("file:cs_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		StorageDir: b.TempDir(),
	})
	if err != nil {
		b.Fatalf("NewCedarStayApp: %v", err)
	}
	b.Cleanup(func() { _ = cs.Close(b.Context()) })

	lRec := httptest.NewRecorder()
	lReq := httptest.NewRequest(http.MethodPost, "/api/v1/listings", strings.NewReader(`{"title":"Bench Cabin","location":"Tahoe","nightly_cents":15000}`))
	lReq.Header.Set("Content-Type", "application/json")
	cs.App.ServeHTTP(lRec, lReq)
	var lOut map[string]any
	_ = json.Unmarshal(lRec.Body.Bytes(), &lOut)
	lid := int64(lOut["id"].(float64))

	// Book a fixed range so benchmark exercises the transactional overlap rejection path
	bRec := httptest.NewRecorder()
	bReq := httptest.NewRequest(http.MethodPost, "/api/v1/bookings", strings.NewReader(
		fmt.Sprintf(`{"listing_id":%d,"guest_email":"first@bench.io","check_in":"2026-09-01","check_out":"2026-09-05"}`, lid),
	))
	bReq.Header.Set("Content-Type", "application/json")
	cs.App.ServeHTTP(bRec, bReq)

	overlapPayload := fmt.Sprintf(`{"listing_id":%d,"guest_email":"dup@bench.io","check_in":"2026-09-02","check_out":"2026-09-04"}`, lid)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/bookings", strings.NewReader(overlapPayload))
		req.Header.Set("Content-Type", "application/json")
		cs.App.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			b.Fatalf("expected 409, got %d: %s", rec.Code, rec.Body.String())
		}
	}
}
