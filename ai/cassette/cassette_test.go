package cassette

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nuulabhq/goforest/core"
)

func TestHTTPCassetteRecordReplayAndScrubSecrets(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"reply":"hello cassette"}`))
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "http.json")

	// Record phase
	recTr, err := NewTransport(path, ModeAuto, srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: recTr}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/chat", strings.NewReader(`{"hi":1}`))
	req.Header.Set("Authorization", "Bearer super-secret-key")
	req.Header.Set("X-API-Key", "another-secret")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != `{"reply":"hello cassette"}` {
		t.Fatalf("recorded body = %q", string(body))
	}
	if err := recTr.Save(); err != nil {
		t.Fatal(err)
	}

	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "super-secret-key") || strings.Contains(string(raw), "another-secret") {
		t.Fatalf("cassette leaked secret header: %s", string(raw))
	}

	// Replay phase (server closed -> proves zero network calls)
	srv.Close()
	repTr, err := NewTransport(path, ModeAuto, nil)
	if err != nil {
		t.Fatal(err)
	}
	client2 := &http.Client{Transport: repTr}
	req2, _ := http.NewRequest(http.MethodPost, "http://offline.invalid/v1/chat", strings.NewReader(`{"hi":1}`))
	resp2, err := client2.Do(req2)
	if err != nil {
		t.Fatalf("replay failed: %v", err)
	}
	body2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if string(body2) != `{"reply":"hello cassette"}` || hits.Load() != 1 {
		t.Fatalf("replay mismatch: body=%q hits=%d", string(body2), hits.Load())
	}
}

type fakeToolModel struct {
	calls atomic.Int32
}

func (f *fakeToolModel) Generate(context.Context, string, ...core.Option) (string, error) {
	return "", nil
}
func (f *fakeToolModel) GenerateChat(context.Context, []core.Message, ...core.Option) (string, error) {
	return "", nil
}
func (f *fakeToolModel) Stream(context.Context, string, ...core.Option) (<-chan string, error) {
	return nil, nil
}
func (f *fakeToolModel) StreamChat(context.Context, []core.Message, ...core.Option) (<-chan string, error) {
	return nil, nil
}
func (f *fakeToolModel) GenerateWithTools(_ context.Context, _ core.ModelRequest) (*core.ModelResponse, error) {
	f.calls.Add(1)
	return &core.ModelResponse{Text: "deterministic output", Model: "test-model"}, nil
}

func TestModelCassetteRecordAndReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model.json")
	inner := &fakeToolModel{}

	rec, err := WrapModel(path, ModeRecord, inner)
	if err != nil {
		t.Fatal(err)
	}
	out, err := rec.Generate(context.Background(), "hello")
	if err != nil || out != "deterministic output" {
		t.Fatalf("record Generate: out=%q err=%v", out, err)
	}
	if err := rec.Save(); err != nil {
		t.Fatal(err)
	}

	rep, err := WrapModel(path, ModeReplay, nil)
	if err != nil {
		t.Fatal(err)
	}
	out2, err := rep.Generate(context.Background(), "hello")
	if err != nil || out2 != "deterministic output" || inner.calls.Load() != 1 {
		t.Fatalf("replay Generate: out=%q err=%v calls=%d", out2, err, inner.calls.Load())
	}
}
