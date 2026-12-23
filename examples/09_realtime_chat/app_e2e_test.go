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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/e2e"
)

func readWSUntilEvent(t *testing.T, ws *e2e.WSClient, wantEvent string) forest.WSReply {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := ws.ReadText(time.Until(deadline))
		if err != nil {
			t.Fatalf("waiting for WS event %q failed: %v", wantEvent, err)
		}
		var rep forest.WSReply
		if err := json.Unmarshal([]byte(raw), &rep); err != nil {
			t.Fatalf("unmarshal WSReply %q: %v", raw, err)
		}
		if rep.Event == wantEvent {
			return rep
		}
	}
	t.Fatalf("timed out waiting for WS event %q", wantEvent)
	return forest.WSReply{}
}

func TestHollowChatE2E(t *testing.T) {
	const memberToken = "hollow-e2e-member-tok"
	hc, err := NewHollowChatApp(t.Context(), AppConfig{
		SQLiteDSN:   fmt.Sprintf("file:hollowchat_e2e_%d?mode=memory&cache=shared", time.Now().UnixNano()),
		MemberToken: memberToken,
	})
	if err != nil {
		t.Fatalf("NewHollowChatApp: %v", err)
	}
	defer hc.Close(t.Context())

	suite := e2e.Start(t, hc.App)

	// 1. Create a public channel and a private channel
	var general Channel
	suite.Post("/api/channels").JSON(map[string]any{
		"name":    "general",
		"private": false,
	}).Do().ExpectCreated().DecodeJSON(&general)

	var secretCh Channel
	suite.Post("/api/channels").JSON(map[string]any{
		"name":    "exec-private",
		"private": true,
	}).Do().ExpectCreated().DecodeJSON(&secretCh)

	presenceRoom := fmt.Sprintf("presence-ch:%d", general.ID)
	privateRoom := fmt.Sprintf("private-ch:%d", secretCh.ID)

	// 2. Connect TWO real WebSocket clients over live TCP
	wsAlice := suite.WebSocket("/ws?user=alice&token=" + memberToken)
	defer wsAlice.Close()

	wsBob := suite.WebSocket("/ws?user=bob&token=" + memberToken)
	defer wsBob.Close()

	// Also connect a guest without member token to verify private-ch:<id> auth rejects guests!
	wsGuest := suite.WebSocket("/ws?user=guest")
	defer wsGuest.Close()

	wsGuest.SendJSON(forest.WSMessage{Event: "join", Room: privateRoom, AckID: "guest-deny"})
	denyRep := readWSUntilEvent(t, wsGuest, "error")
	if !strings.Contains(denyRep.Error, "unauthorized") {
		t.Fatalf("expected unauthorized error for guest joining private channel, got %+v", denyRep)
	}

	// Authorized member Alice can join private-ch:<id>
	wsAlice.SendJSON(forest.WSMessage{Event: "join", Room: privateRoom, AckID: "alice-priv"})
	_ = readWSUntilEvent(t, wsAlice, "ack")

	// 3. Verify per-message WSGuard blocks msg:send before joining presenceRoom
	unjoinedPayload, _ := json.Marshal(SendMessageWSReq{ChannelID: general.ID, Body: "should fail"})
	wsAlice.SendJSON(forest.WSMessage{Event: "msg:send", Room: presenceRoom, Data: unjoinedPayload, AckID: "unjoined"})
	guardErr := readWSUntilEvent(t, wsAlice, "error")
	if !strings.Contains(guardErr.Error, "join room") {
		t.Fatalf("expected WSGuard room membership error, got %+v", guardErr)
	}

	// 4. Both Alice & Bob join presence-ch:<id> and verify presence count == 2
	wsAlice.SendJSON(forest.WSMessage{Event: "join", Room: presenceRoom, AckID: "alice-join"})
	_ = readWSUntilEvent(t, wsAlice, "ack")

	wsBob.SendJSON(forest.WSMessage{Event: "join", Room: presenceRoom, AckID: "bob-join"})
	_ = readWSUntilEvent(t, wsBob, "ack")
	// Alice receives Bob's presence:join
	_ = readWSUntilEvent(t, wsAlice, "presence:join")

	wsAlice.SendJSON(forest.WSMessage{Event: "presence", Room: presenceRoom, AckID: "pres-1"})
	presRep := readWSUntilEvent(t, wsAlice, "presence")
	members, ok := presRep.Data.([]any)
	if !ok || len(members) != 2 {
		t.Fatalf("expected presence count=2, got %+v", presRep.Data)
	}

	// 5. Client 1 (Alice) sends typing & 3 messages via msg:send -> BOTH clients receive msg:new broadcast
	typingData, _ := json.Marshal(TypingWSReq{ChannelID: general.ID, Typing: true})
	wsAlice.SendJSON(forest.WSMessage{Event: "typing", Room: presenceRoom, Data: typingData, AckID: "t1"})
	_ = readWSUntilEvent(t, wsBob, "typing")
	_ = readWSUntilEvent(t, wsAlice, "typing:ack")

	bodies := []string{"Hello HollowChat!", "Message two", "Message three"}
	for i, text := range bodies {
		rawData, _ := json.Marshal(SendMessageWSReq{ChannelID: general.ID, Body: text})
		wsAlice.SendJSON(forest.WSMessage{
			Event: "msg:send",
			Room:  presenceRoom,
			Data:  rawData,
			AckID: fmt.Sprintf("m-%d", i+1),
		})

		aliceRecv := readWSUntilEvent(t, wsAlice, "msg:new")
		bobRecv := readWSUntilEvent(t, wsBob, "msg:new")
		if !strings.Contains(fmt.Sprint(aliceRecv.Data), text) {
			t.Fatalf("Alice did not receive expected message %q: %+v", text, aliceRecv)
		}
		if !strings.Contains(fmt.Sprint(bobRecv.Data), text) {
			t.Fatalf("Bob did not receive expected message %q: %+v", text, bobRecv)
		}
	}

	// 6. Verify messages persisted in SQLite & cursor-paginated history (CursorPaginate)
	var page1 struct {
		Items      []Message `json:"items"`
		NextCursor int64     `json:"next_cursor"`
		HasMore    bool      `json:"has_more"`
	}
	suite.Get(fmt.Sprintf("/api/channels/%d/messages?limit=2", general.ID)).Do().ExpectOK().DecodeJSON(&page1)
	if len(page1.Items) != 2 || !page1.HasMore || page1.NextCursor == 0 {
		t.Fatalf("unexpected page1 cursor pagination: %+v", page1)
	}
	if page1.Items[0].Body != "Hello HollowChat!" || page1.Items[0].Sender != "alice" {
		t.Fatalf("unexpected first persisted message: %+v", page1.Items[0])
	}

	var page2 struct {
		Items      []Message `json:"items"`
		NextCursor any       `json:"next_cursor"`
		HasMore    bool      `json:"has_more"`
	}
	suite.Get(fmt.Sprintf("/api/channels/%d/messages?limit=2&cursor=%d", general.ID, page1.NextCursor)).Do().ExpectOK().DecodeJSON(&page2)
	if len(page2.Items) != 1 || page2.HasMore || page2.Items[0].Body != "Message three" {
		t.Fatalf("unexpected page2 cursor pagination: %+v", page2)
	}

	// 7. Upload a file to storage.MemoryDisk and download via forest.StreamableFile
	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)
	partHdr := make(textproto.MIMEHeader)
	partHdr.Set("Content-Disposition", `form-data; name="file"; filename="design-notes.txt"`)
	partHdr.Set("Content-Type", "text/plain")
	pw, _ := mw.CreatePart(partHdr)
	const fileContent = "HollowChat architecture notes v1.0"
	_, _ = pw.Write([]byte(fileContent))
	_ = mw.Close()

	upReq, _ := http.NewRequest(http.MethodPost, suite.URL(fmt.Sprintf("/api/channels/%d/files", general.ID)), &bodyBuf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upResp, err := http.DefaultClient.Do(upReq)
	if err != nil {
		t.Fatalf("upload request failed: %v", err)
	}
	upBytes, _ := io.ReadAll(upResp.Body)
	_ = upResp.Body.Close()
	if upResp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 on file upload, got %d: %s", upResp.StatusCode, string(upBytes))
	}

	var upOut struct {
		DownloadURL string `json:"download_url"`
	}
	if err := json.Unmarshal(upBytes, &upOut); err != nil || upOut.DownloadURL == "" {
		t.Fatalf("invalid upload response: %s", string(upBytes))
	}

	dlResp := suite.Get(upOut.DownloadURL).Do().
		ExpectOK().
		ExpectHeaderContains("Content-Disposition", "design-notes.txt").
		ExpectHeader("Content-Length", strconv.Itoa(len(fileContent)))
	if string(dlResp.Body) != fileContent {
		t.Fatalf("downloaded file mismatch: got %q, want %q", string(dlResp.Body), fileContent)
	}
}

func BenchmarkHollowChatCursorHistory(b *testing.B) {
	hc, err := NewHollowChatApp(b.Context(), AppConfig{
		SQLiteDSN: fmt.Sprintf("file:hollowchat_bench_%d?mode=memory&cache=shared", time.Now().UnixNano()),
	})
	if err != nil {
		b.Fatalf("NewHollowChatApp: %v", err)
	}
	b.Cleanup(func() { _ = hc.Close(b.Context()) })

	ch := Channel{Name: "bench-room"}
	if err := hc.Channels.Create(b.Context(), &ch); err != nil {
		b.Fatalf("seed channel: %v", err)
	}
	for i := 0; i < 25; i++ {
		m := Message{ChannelID: ch.ID, Sender: "alice", Body: fmt.Sprintf("bench message %d", i+1)}
		if err := hc.Messages.Create(b.Context(), &m); err != nil {
			b.Fatalf("seed message: %v", err)
		}
	}

	path := fmt.Sprintf("/api/channels/%d/messages?limit=10", ch.ID)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec := httptest.NewRecorder()
		hc.App.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			b.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	}
}
