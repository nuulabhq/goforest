package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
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

func mustReadWS(t *testing.T, ws *e2e.WSClient) forest.WSReply {
	t.Helper()
	txt, err := ws.ReadText(3 * time.Second)
	if err != nil {
		t.Fatalf("ws ReadText: %v", err)
	}
	var rep forest.WSReply
	if err := json.Unmarshal([]byte(txt), &rep); err != nil {
		t.Fatalf("unmarshal WSReply %q: %v", txt, err)
	}
	return rep
}

func TestBirchBoardE2E(t *testing.T) {
	bb, err := NewBirchBoardApp(t.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:bb_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		t.Fatalf("NewBirchBoardApp: %v", err)
	}
	defer bb.Close(t.Context())

	suite := e2e.Start(t, bb.App)

	// 1. Create board & verify 0-issue localized pluralization (FR & ES)
	bRes := suite.Post("/api/v1/boards").JSON(map[string]any{
		"key":  "CORE",
		"name": "Core Platform",
	}).Do().ExpectCreated()
	boardID := jsonStr(t, bRes, "$.id")
	var boardIDInt int64
	_, _ = fmt.Sscanf(boardID, "%d", &boardIDInt)

	suite.Get("/api/v1/boards/" + boardID + "/issues").
		Header("Accept-Language", "fr-FR, en;q=0.5").
		Do().ExpectOK().
		ExpectJSONPath("$.heading", "Tableau Core Platform").
		ExpectJSONPath("$.summary", "aucun ticket")

	// 2. Create labels & issues with ManyToMany labels
	l1Res := suite.Post("/api/v1/labels").JSON(map[string]any{"name": "bug", "color": "#dc2626"}).Do().ExpectCreated()
	l2Res := suite.Post("/api/v1/labels").JSON(map[string]any{"name": "urgent", "color": "#ea580c"}).Do().ExpectCreated()
	var l1ID, l2ID int64
	_, _ = fmt.Sscanf(jsonStr(t, l1Res, "$.id"), "%d", &l1ID)
	_, _ = fmt.Sscanf(jsonStr(t, l2Res, "$.id"), "%d", &l2ID)

	iss1Res := suite.Post("/api/v1/issues").JSON(map[string]any{
		"board_id":       boardIDInt,
		"title":          "Fix race condition in scheduler",
		"status":         "todo",
		"assignee_email": "dev@birchboard.dev",
		"label_ids":      []int64{l1ID, l2ID},
	}).Do().ExpectCreated()
	iss1ID := jsonStr(t, iss1Res, "$.id")
	var iss1IDInt int64
	_, _ = fmt.Sscanf(iss1ID, "%d", &iss1IDInt)

	// Verify 1-issue Spanish pluralization + ManyToMany Labels preload!
	oneIssue := suite.Get("/api/v1/boards/" + boardID + "/issues").
		Header("Accept-Language", "es-ES").
		Do().ExpectOK()
	oneIssue.ExpectJSONPath("$.heading", "Tablero Core Platform")
	oneIssue.ExpectJSONPath("$.summary", "1 incidencia")
	oneIssue.ExpectBodyContains(`"bug"`).ExpectBodyContains(`"urgent"`)

	// Create 2nd issue and verify multi-issue French pluralization ("2 tickets")
	suite.Post("/api/v1/issues").JSON(map[string]any{
		"board_id":  boardIDInt,
		"title":     "Add dark mode toggle",
		"label_ids": []int64{l1ID},
	}).Do().ExpectCreated()

	suite.Get("/api/v1/boards/" + boardID + "/issues").
		Header("Accept-Language", "fr-CA, fr;q=0.8").
		Do().ExpectOK().
		ExpectJSONPath("$.summary", "2 tickets")

	// 3. Connect WS client to presence-board:<id>
	ws := suite.WebSocket("/ws?user=lead@birchboard.dev")
	defer ws.Close()

	// Reject unauthorized/non-existent board presence room
	ws.SendJSON(forest.WSMessage{Event: "join", Room: "presence-board:9999", AckID: "deny-1"})
	deny := mustReadWS(t, ws)
	if deny.Event != "error" {
		t.Fatalf("expected error joining nonexistent presence board, got %+v", deny)
	}

	// Join valid presence-board:1 room
	room := "presence-board:" + boardID
	ws.SendJSON(forest.WSMessage{Event: "join", Room: room, AckID: "join-1"})
	r1 := mustReadWS(t, ws)
	r2 := mustReadWS(t, ws)
	if r1.Event != "presence:join" && r2.Event != "presence:join" {
		t.Fatalf("expected presence:join, got %+v and %+v", r1, r2)
	}

	// 4. Send typed `card:move` event -> expect `card:moved` broadcast + `notification` realtime push + `card:move:ack`!
	moveData, _ := json.Marshal(CardMoveReq{
		BoardID:  boardIDInt,
		IssueID:  iss1IDInt,
		ToStatus: "in_progress",
	})
	ws.SendJSON(forest.WSMessage{
		Event: "card:move",
		Room:  room,
		Data:  moveData,
		AckID: "mv-1",
	})

	eventsSeen := make(map[string]forest.WSReply)
	for i := 0; i < 3; i++ {
		rep := mustReadWS(t, ws)
		eventsSeen[rep.Event] = rep
	}
	if _, ok := eventsSeen["card:moved"]; !ok {
		t.Fatalf("expected card:moved broadcast, got events: %+v", eventsSeen)
	}
	if _, ok := eventsSeen["notification"]; !ok {
		t.Fatalf("expected realtime notification frame, got events: %+v", eventsSeen)
	}
	ack, ok := eventsSeen["card:move:ack"]
	if !ok || ack.AckID != "mv-1" {
		t.Fatalf("expected card:move:ack with ack_id=mv-1, got %+v", ack)
	}

	// 5. Verify status persisted in SQLite & multi-channel notifications (mail + database inbox)
	suite.Get("/api/v1/issues/" + iss1ID).Do().
		ExpectOK().
		ExpectJSONPath("$.status", "in_progress").
		ExpectBodyContains(`"urgent"`)

	if !bb.FakeMail.HasSentTo("dev@birchboard.dev", "in_progress") {
		t.Fatalf("expected mail notification sent to dev@birchboard.dev")
	}

	suite.Get("/api/v1/notifications?user=dev@birchboard.dev").Do().
		ExpectOK().
		ExpectJSONPath("$.unread", float64(1)).
		ExpectBodyContains("Fix race condition in scheduler")
}

func BenchmarkBirchBoardPreloadManyToMany(b *testing.B) {
	bb, err := NewBirchBoardApp(b.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:bb_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		b.Fatalf("NewBirchBoardApp: %v", err)
	}
	b.Cleanup(func() { _ = bb.Close(b.Context()) })

	postJSON := func(path, body string) map[string]any {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		bb.App.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}

	boardID := int64(postJSON("/api/v1/boards", `{"key":"BNCH","name":"Bench Board"}`)["id"].(float64))
	l1 := int64(postJSON("/api/v1/labels", `{"name":"perf"}`)["id"].(float64))
	l2 := int64(postJSON("/api/v1/labels", `{"name":"backend"}`)["id"].(float64))

	for i := 0; i < 15; i++ {
		postJSON("/api/v1/issues", fmt.Sprintf(`{"board_id":%d,"title":"Bench Issue %d","label_ids":[%d,%d]}`, boardID, i, l1, l2))
	}

	url := fmt.Sprintf("/api/v1/boards/%d/issues", boardID)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, url, nil)
		req.Header.Set("Accept-Language", "fr-FR")
		bb.App.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	}
}
