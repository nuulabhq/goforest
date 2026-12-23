package workspace_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/workspace"
)

// echoLLM answers every tool-loop call with plain text after a short delay.
type echoLLM struct{ wsMockLLM }

func (e *echoLLM) GenerateWithTools(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	time.Sleep(2 * time.Millisecond)
	return &core.ModelResponse{Text: "ack"}, nil
}

func TestRunTurn_ConcurrentTurnsOnOneSessionKeepAllHistory(t *testing.T) {
	dir := t.TempDir()
	ag, err := workspace.NewAgent(workspace.AgentConfig{WorkspaceDir: dir, Model: &echoLLM{}, MaxContextMessages: 1000})
	if err != nil {
		t.Fatal(err)
	}
	const n = 12
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := ag.RunTurn(context.Background(), "shared", "u", fmt.Sprintf("msg-%d", i)); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()

	sess, err := ag.LoadSession(context.Background(), "shared")
	if err != nil {
		t.Fatal(err)
	}
	if len(sess.Turns) != n || len(sess.History) != 2*n {
		t.Fatalf("lost writes: turns=%d history=%d, want %d/%d", len(sess.Turns), len(sess.History), n, 2*n)
	}
	for i, turn := range sess.Turns {
		if turn.Index != i+1 {
			t.Fatalf("turn %d has index %d", i, turn.Index)
		}
	}
}

func TestGetOrCreateSession_CorruptFileIsNotOverwritten(t *testing.T) {
	dir := t.TempDir()
	ag, _ := workspace.NewAgent(workspace.AgentConfig{WorkspaceDir: dir, Model: &echoLLM{}})
	path := filepath.Join(dir, ".forest", "sessions", "s1.json")
	os.MkdirAll(filepath.Dir(path), 0o755)
	os.WriteFile(path, []byte(`{"id":"s1","history":[`), 0o644)

	if _, err := ag.GetOrCreateSession(context.Background(), "s1", "u"); err == nil {
		t.Fatal("expected error for corrupt session")
	}
	if _, err := ag.RunTurn(context.Background(), "s1", "u", "hi"); err == nil {
		t.Fatal("expected RunTurn to fail on corrupt session")
	}
	data, _ := os.ReadFile(path)
	if string(data) != `{"id":"s1","history":[` {
		t.Fatalf("corrupt session overwritten: %q", data)
	}

	// A missing session is still created.
	sess, err := ag.GetOrCreateSession(context.Background(), "new", "u")
	if err != nil || sess.ID != "new" {
		t.Fatalf("sess=%v err=%v", sess, err)
	}
}

type failingStore struct{ workspace.SessionStore }

var errBackend = errors.New("backend down")

func (failingStore) Load(ctx context.Context, id string) (*workspace.Session, error) {
	return nil, errBackend
}

func (failingStore) Save(ctx context.Context, s *workspace.Session) error {
	panic("Save must not be called when Load fails")
}

func TestGetOrCreateSession_StoreErrorReturned(t *testing.T) {
	ag, _ := workspace.NewAgent(workspace.AgentConfig{WorkspaceDir: t.TempDir(), Model: &echoLLM{}, Store: failingStore{}})
	if _, err := ag.GetOrCreateSession(context.Background(), "x", ""); !errors.Is(err, errBackend) {
		t.Fatalf("err=%v", err)
	}
}

func TestFileSessionStore_NotFoundError(t *testing.T) {
	st := workspace.NewFileSessionStore(t.TempDir())
	_, err := st.Load(context.Background(), "missing")
	if !errors.Is(err, workspace.ErrSessionNotFound) || !errors.Is(err, fs.ErrNotExist) || !workspace.IsSessionNotFound(err) {
		t.Fatalf("err=%v", err)
	}
}

func TestFileMemoryProvider_CorruptFileIsError(t *testing.T) {
	dir := t.TempDir()
	prov := workspace.NewFileMemoryProvider(dir)
	ctx := context.Background()
	if err := prov.Save(ctx, "prefs", "global", "k", "v"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".forest", "memory", "prefs", "global.json")
	os.WriteFile(path, []byte("{broken"), 0o644)

	if _, err := prov.Recall(ctx, "prefs", "global", ""); err == nil {
		t.Fatal("Recall on corrupt file should fail")
	}
	if err := prov.Save(ctx, "prefs", "global", "k2", "v2"); err == nil {
		t.Fatal("Save on corrupt file should fail")
	}
	if err := prov.Remove(ctx, "prefs", "global", "k"); err == nil {
		t.Fatal("Remove on corrupt file should fail")
	}
	data, _ := os.ReadFile(path)
	if string(data) != "{broken" {
		t.Fatalf("corrupt memory overwritten: %q", data)
	}

	// RunTurn surfaces the error instead of silently continuing.
	ag, _ := workspace.NewAgent(workspace.AgentConfig{
		WorkspaceDir: dir, Model: &echoLLM{},
		MemorySlots: []workspace.MemorySlot{{Name: "prefs", Provider: prov, Scope: workspace.GlobalScope}},
	})
	if _, err := ag.RunTurn(ctx, "s", "u", "hi"); err == nil {
		t.Fatal("expected RunTurn to fail on corrupt memory slot")
	}
}

func TestLoadSkills_SkipsDotfilesAndAppleDouble(t *testing.T) {
	dir := t.TempDir()
	skills := filepath.Join(dir, "agent", "skills")
	os.MkdirAll(skills, 0o755)
	os.WriteFile(filepath.Join(skills, "deploy.md"), []byte("# Deploy"), 0o644)
	os.WriteFile(filepath.Join(skills, "._deploy.md"), []byte{0x00, 0x05, 0x16, 0x07}, 0o644)
	os.WriteFile(filepath.Join(skills, ".hidden.md"), []byte("hidden"), 0o644)
	os.WriteFile(filepath.Join(skills, "notes.txt"), []byte("x"), 0o644)

	ag, err := workspace.NewAgent(workspace.AgentConfig{WorkspaceDir: dir, Model: &echoLLM{}})
	if err != nil {
		t.Fatal(err)
	}
	got := ag.Skills()
	if len(got) != 1 || got["deploy"] != "# Deploy" {
		t.Fatalf("skills=%v", got)
	}
}
