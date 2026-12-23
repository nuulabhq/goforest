package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/e2e"
	"github.com/nuulabhq/goforest/orm"
)

func TestSpruceTixE2E(t *testing.T) {
	tix, err := NewSpruceTixApp(t.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:sprucetix_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		t.Fatalf("NewSpruceTixApp: %v", err)
	}
	defer tix.Close(t.Context())

	// 1. Seed event with capacity 2 using orm.Factory
	ev, err := tix.EventFactory.State(func(e *Event) {
		e.Name = "Go Systems Live 2026"
		e.Capacity = 2
	}).Create(t.Context())
	if err != nil {
		t.Fatalf("EventFactory.Create: %v", err)
	}
	if ev.Version != 1 {
		t.Fatalf("expected initial optimistic lock version 1, got %d", ev.Version)
	}

	suite := e2e.Start(t, tix.App)

	// 2. Connect to live attendance SSE stream before check-ins
	sse := suite.SSE(fmt.Sprintf("/api/events/%d/attendance/stream", ev.ID))
	defer sse.Close()

	initEv := sse.ExpectEvent("attendance", 3*time.Second)
	var snap0 AttendanceSnapshot
	if err := json.Unmarshal([]byte(initEv.Data), &snap0); err != nil {
		t.Fatalf("decode initial SSE snapshot: %v", err)
	}
	if snap0.CheckedIn != 0 || snap0.Capacity != 2 {
		t.Fatalf("unexpected initial snapshot: %+v", snap0)
	}

	// 3. Purchase 2 tickets -> both succeed; 3rd rejected as sold out (409)
	var p1, p2 struct {
		Ticket     TicketPass `json:"ticket"`
		EventSold  int        `json:"event_sold"`
		Version    int64      `json:"version"`
		CheckinURL string     `json:"checkin_url"`
	}
	suite.Post(fmt.Sprintf("/api/events/%d/purchase", ev.ID)).JSON(map[string]any{
		"holder_email": "maya@attendee.dev",
	}).Do().ExpectCreated().DecodeJSON(&p1)

	suite.Post(fmt.Sprintf("/api/events/%d/purchase", ev.ID)).JSON(map[string]any{
		"holder_email": "liam@attendee.dev",
	}).Do().ExpectCreated().DecodeJSON(&p2)

	if p1.Version != 2 || p2.Version != 3 || p2.EventSold != 2 {
		t.Fatalf("unexpected optimistic lock versions/sold: p1=%+v p2=%+v", p1, p2)
	}

	// 3rd purchase must fail with 409 Conflict (sold out)
	suite.Post(fmt.Sprintf("/api/events/%d/purchase", ev.ID)).JSON(map[string]any{
		"holder_email": "late@attendee.dev",
	}).Do().ExpectStatus(http.StatusConflict)

	// Also verify optimistic locking rejects stale version updates directly
	stale := *ev // still holds version=1
	stale.Name = "Stale Overwrite"
	if err := tix.Events.Update(t.Context(), &stale); !errors.Is(err, orm.ErrOptimisticLock) {
		t.Fatalf("expected orm.ErrOptimisticLock on stale version update, got %v", err)
	}

	// 4. Verify ticket confirmation emails + attachments sent via FakeMail
	sent := tix.FakeMail.Sent()
	if len(sent) != 2 {
		t.Fatalf("expected 2 confirmation emails sent, got %d", len(sent))
	}
	if !tix.FakeMail.HasSentTo("maya@attendee.dev", "Go Systems Live 2026") ||
		!tix.FakeMail.HasSentTo("liam@attendee.dev", "Go Systems Live 2026") {
		t.Fatalf("missing expected ticket emails: %+v", sent)
	}
	for _, m := range sent {
		if len(m.Attachments) != 1 || len(m.Attachments[0].Data) == 0 {
			t.Fatalf("expected ticket attachment on email to %v, got %+v", m.To, m.Attachments)
		}
	}

	// 5. Tampered check-in URL rejected with 403
	suite.Post(p1.CheckinURL + "tampered").Do().ExpectStatus(http.StatusForbidden)

	// 6. Check in attendee #1 via signed QR URL -> SSE emits checked_in: 1
	suite.Post(p1.CheckinURL).Do().
		ExpectOK().
		ExpectJSONPath("$.checked_in", true).
		ExpectJSONPath("$.total_checked_in", 1)

	ev1 := sse.ExpectEvent("attendance", 3*time.Second)
	var snap1 AttendanceSnapshot
	_ = json.Unmarshal([]byte(ev1.Data), &snap1)
	if snap1.CheckedIn != 1 || snap1.Sold != 2 {
		t.Fatalf("expected SSE attendance checked_in=1 sold=2, got %+v", snap1)
	}

	// Duplicate check-in on ticket #1 rejected with 409 Conflict!
	suite.Post(p1.CheckinURL).Do().ExpectStatus(http.StatusConflict)

	// 7. Check in attendee #2 -> SSE emits checked_in: 2
	suite.Post(p2.CheckinURL).Do().
		ExpectOK().
		ExpectJSONPath("$.total_checked_in", 2)

	ev2 := sse.ExpectEvent("attendance", 3*time.Second)
	var snap2 AttendanceSnapshot
	_ = json.Unmarshal([]byte(ev2.Data), &snap2)
	if snap2.CheckedIn != 2 {
		t.Fatalf("expected SSE attendance checked_in=2, got %+v", snap2)
	}
}

func BenchmarkSpruceTixEventLookup(b *testing.B) {
	tix, err := NewSpruceTixApp(b.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:sprucetix_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		b.Fatalf("NewSpruceTixApp: %v", err)
	}
	b.Cleanup(func() { _ = tix.Close(b.Context()) })

	ev, err := tix.EventFactory.Create(b.Context())
	if err != nil {
		b.Fatalf("seed event: %v", err)
	}
	path := fmt.Sprintf("/api/events/%d", ev.ID)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		tix.App.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			b.Fatalf("status %d", rec.Code)
		}
	}
}
