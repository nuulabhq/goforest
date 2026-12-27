package httpclient_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/httpclient"
	"github.com/nuulabhq/goforest/trace"
)

func TestHTTPClientRawStreamingAndCancellation(t *testing.T) {
	firstChunkSent := make(chan struct{})
	releaseSecondChunk := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/stream":
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("X-Trace-Seen", r.Header.Get(trace.TraceParentKey))
			flusher, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("chunk-1\n"))
			if flusher != nil {
				flusher.Flush()
			}
			// Sleep past client's short Config.Timeout to prove streaming relies on ctx, not Config.Timeout.
			time.Sleep(80 * time.Millisecond)
			_, _ = w.Write([]byte("chunk-2\n"))
			if flusher != nil {
				flusher.Flush()
			}
		case "/cancel-stream":
			w.Header().Set("Content-Type", "application/octet-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("part-1:"))
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case <-firstChunkSent:
			default:
				close(firstChunkSent)
			}
			select {
			case <-r.Context().Done():
				return
			case <-releaseSecondChunk:
				_, _ = w.Write([]byte("part-2"))
			}
		case "/not-found":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("detailed-error-body-that-exceeds-small-limit"))
		}
	}))
	defer srv.Close()
	defer close(releaseSecondChunk)

	store := trace.NewMemoryStore(50)
	trace.SetRecorder(store)
	defer trace.SetRecorder(nil)

	client := httpclient.New(httpclient.Config{
		BaseURL: srv.URL,
		Timeout: 40 * time.Millisecond, // intentionally shorter than /stream duration
	})

	// 1. DoRaw returns unbuffered response with explicit Close ownership and allows the body to outlive Config.Timeout.
	ctx, root := trace.Start(t.Context(), trace.KindHTTP, "GET /raw-caller")
	rawResp, err := client.DoRaw(ctx, http.MethodGet, "/stream", nil)
	if err != nil {
		t.Fatalf("DoRaw: %v", err)
	}
	body, err := io.ReadAll(rawResp.Body)
	if err != nil {
		t.Fatalf("ReadAll raw body: %v", err)
	}
	if err := rawResp.Close(); err != nil {
		t.Fatalf("RawResponse.Close: %v", err)
	}
	root.End(nil)

	if string(body) != "chunk-1\nchunk-2\n" {
		t.Fatalf("unexpected stream body: %q", string(body))
	}
	if rawResp.Headers.Get("X-Trace-Seen") == "" {
		t.Fatalf("expected W3C traceparent propagated on DoRaw")
	}

	// 2. DoRaw non-2xx leaves body unread until caller inspects or calls ErrOnStatus.
	errResp, err := client.DoRaw(t.Context(), http.MethodGet, "/not-found", nil)
	if err != nil {
		t.Fatalf("DoRaw 404 should not error before body check: %v", err)
	}
	stErr := errResp.ErrOnStatus(14)
	var statusErr *httpclient.StatusError
	if !errors.As(stErr, &statusErr) || statusErr.Status != http.StatusNotFound || statusErr.Body != "detailed-error" {
		t.Fatalf("expected bounded StatusError, got %v", stErr)
	}

	// 3. Stream checks status and guarantees body cleanup.
	var streamed bytes.Buffer
	if err := client.Stream(t.Context(), http.MethodGet, "/stream", nil, func(r *httpclient.RawResponse) error {
		_, copyErr := io.Copy(&streamed, r.Body)
		return copyErr
	}); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if streamed.String() != "chunk-1\nchunk-2\n" {
		t.Fatalf("unexpected Stream output: %q", streamed.String())
	}

	// 4. Download aborts cleanly mid-stream when context is cancelled.
	dlCtx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var partial bytes.Buffer
	go func() {
		<-firstChunkSent
		time.Sleep(15 * time.Millisecond)
		cancel()
	}()

	written, _, dlErr := client.Download(dlCtx, "/cancel-stream", &partial)
	if !errors.Is(dlErr, context.Canceled) {
		t.Fatalf("expected context.Canceled from mid-stream Download, got written=%d err=%v", written, dlErr)
	}
}

func TestHTTPClientFormAndMultipartHelpers(t *testing.T) {
	var formAttempts atomic.Int32
	var mpAttempts atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			if formAttempts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
				w.WriteHeader(http.StatusUnsupportedMediaType)
				return
			}
			if err := r.ParseForm(); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"user": r.PostForm.Get("user"),
				"role": r.PostForm.Get("role"),
			})

		case "/upload":
			if r.URL.Query().Get("retry") == "1" && mpAttempts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			mr, err := r.MultipartReader()
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fields := map[string][]string{}
			var fileName, fileCT, fileData string
			for {
				part, err := mr.NextPart()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				b, _ := io.ReadAll(part)
				if part.FileName() != "" {
					fileName = part.FileName()
					fileCT = part.Header.Get("Content-Type")
					fileData = string(b)
				} else {
					fields[part.FormName()] = append(fields[part.FormName()], string(b))
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"title":     strings.Join(fields["title"], ","),
				"tags":      strings.Join(fields["tag"], ","),
				"file_name": fileName,
				"file_ct":   fileCT,
				"file_data": fileData,
			})
		}
	}))
	defer srv.Close()

	client := httpclient.New(httpclient.Config{
		BaseURL:   srv.URL,
		Retries:   2,
		RetryWait: 5 * time.Millisecond,
	})

	// 1. URL-encoded PostForm with retries and JSON response decode.
	formRes, err := httpclient.PostForm[map[string]string](t.Context(), client, "/login", url.Values{
		"user": {"ranger"},
		"role": {"lead"},
	})
	if err != nil {
		t.Fatalf("PostForm: %v", err)
	}
	if formAttempts.Load() != 2 || formRes.Data["user"] != "ranger" || formRes.Data["role"] != "lead" {
		t.Fatalf("unexpected PostForm result: attempts=%d data=%+v", formAttempts.Load(), formRes.Data)
	}

	// 2. In-memory MultipartForm supports retries, multiple fields, and custom file Content-Type.
	memForm := httpclient.NewMultipartForm().
		SetField("title", "Trail Report").
		AddField("tag", "north").
		AddField("tag", "bridge").
		AddFileBytes("attachment", "report.txt", []byte("clear path"), "text/plain")

	mpRes, err := httpclient.PostMultipart[map[string]string](t.Context(), client, "/upload", memForm, httpclient.WithQuery("retry", "1"))
	if err != nil {
		t.Fatalf("PostMultipart (bytes): %v", err)
	}
	if mpAttempts.Load() != 2 || mpRes.Data["title"] != "Trail Report" || mpRes.Data["tags"] != "north,bridge" ||
		mpRes.Data["file_name"] != "report.txt" || mpRes.Data["file_ct"] != "text/plain" || mpRes.Data["file_data"] != "clear path" {
		t.Fatalf("unexpected PostMultipart result: attempts=%d data=%+v", mpAttempts.Load(), mpRes.Data)
	}

	// 3. Streaming MultipartForm (io.Reader) streams without buffering full file in memory.
	streamForm := httpclient.NewMultipartForm().
		SetField("title", "Streamed Upload").
		AddFile("attachment", "stream.csv", strings.NewReader("a,b\n1,2\n"), "text/csv")

	rawRes, err := client.PostMultipartRaw(t.Context(), "/upload", streamForm)
	if err != nil {
		t.Fatalf("PostMultipartRaw (streaming): %v", err)
	}
	defer rawRes.Close()
	if err := rawRes.ErrOnStatus(0); err != nil {
		t.Fatalf("PostMultipartRaw status: %v", err)
	}
	var decoded map[string]string
	if err := json.NewDecoder(rawRes.Body).Decode(&decoded); err != nil {
		t.Fatalf("decode streaming multipart response: %v", err)
	}
	if decoded["title"] != "Streamed Upload" || decoded["file_name"] != "stream.csv" ||
		decoded["file_ct"] != "text/csv" || decoded["file_data"] != "a,b\n1,2\n" {
		t.Fatalf("unexpected streaming multipart response: %+v", decoded)
	}

	// 4. PostFormRaw returns unbuffered response with explicit Close ownership.
	rawForm, err := client.PostFormRaw(t.Context(), "/login", url.Values{
		"user": {"scout"},
		"role": {"member"},
	})
	if err != nil {
		t.Fatalf("PostFormRaw: %v", err)
	}
	defer rawForm.Close()
	if err := rawForm.ErrOnStatus(0); err != nil {
		t.Fatalf("PostFormRaw status: %v", err)
	}
	var rawFormData map[string]string
	if err := json.NewDecoder(rawForm.Body).Decode(&rawFormData); err != nil {
		t.Fatalf("decode PostFormRaw: %v", err)
	}
	if rawFormData["user"] != "scout" || rawFormData["role"] != "member" {
		t.Fatalf("unexpected PostFormRaw response: %+v", rawFormData)
	}

	// 5. Cancelling a streaming multipart upload aborts cleanly without hanging.
	upCtx, upCancel := context.WithCancel(t.Context())
	defer upCancel()
	blockingReader := &blockingUploadReader{cancel: upCancel}
	cancelForm := httpclient.NewMultipartForm().
		SetField("title", "Cancelled").
		AddFile("attachment", "slow.bin", blockingReader)
	_, upErr := httpclient.PostMultipart[map[string]string](upCtx, client, "/upload", cancelForm)
	if !errors.Is(upErr, context.Canceled) {
		t.Fatalf("expected context.Canceled on cancelled streaming multipart upload, got %v", upErr)
	}
}

type blockingUploadReader struct {
	sent   bool
	cancel context.CancelFunc
}

func (b *blockingUploadReader) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		n := copy(p, "first-chunk")
		go func() {
			time.Sleep(10 * time.Millisecond)
			b.cancel()
		}()
		return n, nil
	}
	time.Sleep(5 * time.Millisecond)
	return 0, nil
}

func TestHTTPClientDialWebSocketWithForestGateway(t *testing.T) {
	type echoReq struct {
		Text string `json:"text" validate:"required,min=2"`
	}

	var seenAuth, seenTrace, seenCustom, seenQuery string

	gw := forest.NewWSGateway(
		forest.WithWSSubprotocols("forest.v1"),
		forest.WithWSLimits(256, 4096),
		forest.WithWSOnConnect(func(c *forest.WSClient) {
			seenAuth = c.Ctx.Header("Authorization")
			seenTrace = c.Ctx.Header(trace.TraceParentKey)
			seenCustom = c.Ctx.Header("X-Client-Hook")
			seenQuery = c.Ctx.Query("channel")
		}),
	)
	forest.OnTyped(gw, "echo", func(client *forest.WSClient, req echoReq) (any, error) {
		return map[string]string{
			"echo":  req.Text,
			"proto": client.Subprotocol(),
		}, nil
	})

	app := forest.New([]*forest.Module{
		forest.NewModule("rt").Controllers(forest.ControllerFunc(func(r *forest.Router) {
			r.GET("/ws", gw.Handler())
		})),
	})
	if err := app.Init(t.Context()); err != nil {
		t.Fatalf("app.Init: %v", err)
	}
	srv := httptest.NewServer(app)
	defer srv.Close()
	defer gw.Shutdown(t.Context())

	store := trace.NewMemoryStore(50)
	trace.SetRecorder(store)
	defer trace.SetRecorder(nil)

	client := httpclient.New(httpclient.Config{
		BaseURL: srv.URL,
		Timeout: 60 * time.Millisecond, // must only bound handshake, not open WS connection
	}).UseRequest(func(req *http.Request) error {
		req.Header.Set("X-Client-Hook", "active")
		return nil
	})

	ctx, root := trace.Start(t.Context(), trace.KindHTTP, "WS /dial-caller")
	conn, resp, err := client.DialWebSocket(ctx, "/ws", &httpclient.WebSocketOptions{
		Subprotocols: []string{"forest.v1"},
		ReadLimit:    4096,
	}, httpclient.WithBearer("secret-token"), httpclient.WithQuery("channel", "ops"))
	root.End(nil)
	if err != nil {
		t.Fatalf("DialWebSocket: resp=%v err=%v", resp, err)
	}
	defer conn.CloseNow()

	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("expected 101, got %d", resp.StatusCode)
	}
	if conn.Subprotocol() != "forest.v1" {
		t.Fatalf("expected subprotocol forest.v1, got %q", conn.Subprotocol())
	}

	// Wait longer than Config.Timeout (60ms) to confirm handshake timeout does not kill the socket.
	time.Sleep(85 * time.Millisecond)

	opCtx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := wsjson.Write(opCtx, conn, forest.WSMessage{
		Event: "echo",
		AckID: "e1",
		Data:  json.RawMessage(`{"text":"hello outbound ws"}`),
	}); err != nil {
		t.Fatalf("wsjson.Write: %v", err)
	}
	var reply forest.WSReply
	if err := wsjson.Read(opCtx, conn, &reply); err != nil {
		t.Fatalf("wsjson.Read: %v", err)
	}
	if reply.Event != "echo:ack" || reply.AckID != "e1" {
		t.Fatalf("unexpected WSReply: %+v", reply)
	}
	dataMap, ok := reply.Data.(map[string]any)
	if !ok || dataMap["echo"] != "hello outbound ws" || dataMap["proto"] != "forest.v1" {
		t.Fatalf("unexpected echo payload: %#v", reply.Data)
	}

	if seenAuth != "Bearer secret-token" || seenCustom != "active" || seenQuery != "ops" || seenTrace == "" {
		t.Fatalf("missing handshake metadata: auth=%q custom=%q query=%q trace=%q", seenAuth, seenCustom, seenQuery, seenTrace)
	}

	if err := conn.Close(websocket.StatusNormalClosure, "bye"); err != nil {
		t.Fatalf("conn.Close: %v", err)
	}
}
