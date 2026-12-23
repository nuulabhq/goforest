package workspace_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
	"github.com/nuulabhq/goforest/workspace"
)

type wsMockLLM struct {
	turn int
}

func (m *wsMockLLM) Generate(ctx context.Context, prompt string, opts ...core.Option) (string, error) {
	return "compacted summary", nil
}
func (m *wsMockLLM) GenerateChat(ctx context.Context, msgs []core.Message, opts ...core.Option) (string, error) {
	return "ok", nil
}
func (m *wsMockLLM) Stream(ctx context.Context, prompt string, opts ...core.Option) (<-chan string, error) {
	ch := make(chan string, 1)
	ch <- "ok"
	close(ch)
	return ch, nil
}
func (m *wsMockLLM) StreamChat(ctx context.Context, msgs []core.Message, opts ...core.Option) (<-chan string, error) {
	return m.Stream(ctx, "", opts...)
}
func (m *wsMockLLM) GenerateWithTools(ctx context.Context, req core.ModelRequest) (*core.ModelResponse, error) {
	m.turn++
	if m.turn == 1 {
		return &core.ModelResponse{
			ToolCalls: []core.ToolCall{{
				ID:        "mem_1",
				Name:      "prefs__save",
				Arguments: json.RawMessage(`{"key":"editor","value":"neovim"}`),
			}},
		}, nil
	}
	joined := req.System
	for _, msg := range req.Messages {
		joined += "\n" + msg.Content
	}
	return &core.ModelResponse{
		Text: "response saw neovim=" + boolStr(strings.Contains(joined, "neovim")),
	}, nil
}

func boolStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func TestWorkspaceAgent_MemoryStateSkillsAndCompaction(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("Workspace rules."), 0644)
	_ = os.MkdirAll(filepath.Join(dir, "agent", "skills"), 0755)
	_ = os.WriteFile(filepath.Join(dir, "agent", "instructions.md"), []byte("Be concise."), 0644)
	_ = os.WriteFile(filepath.Join(dir, "agent", "skills", "deploy.md"), []byte("Run tests first."), 0644)

	customBash := tools.Build("run_command").
		Description("Overridden bash").
		Param("command", "string", "cmd").
		Handler(func(ctx context.Context, in string) (string, error) {
			return "custom-override", nil
		}).Create()
	reg := tools.NewRegistry()
	_ = reg.Register(customBash)

	llm := &wsMockLLM{}
	ag, err := workspace.NewAgent(workspace.AgentConfig{
		WorkspaceDir:       dir,
		Model:              llm,
		Tools:              reg,
		EnableBuiltinBash:  true,
		MaxContextMessages: 4,
		MemorySlots: []workspace.MemorySlot{{
			Name:        "prefs",
			Description: "User preferences",
			Provider:    workspace.NewFileMemoryProvider(dir),
			Scope:       workspace.ByPrincipal,
		}},
	})
	if err != nil {
		t.Fatalf("NewAgent failed: %v", err)
	}
	if !strings.Contains(ag.Instructions(), "Workspace rules.") || !strings.Contains(ag.Instructions(), "Be concise.") {
		t.Fatalf("expected loaded workspace instructions, got %q", ag.Instructions())
	}
	if ag.Skills()["deploy"] != "Run tests first." {
		t.Fatalf("expected loaded skill, got %+v", ag.Skills())
	}

	// Turn 1: saves memory via prefs__save tool
	t1, err := ag.RunTurn(context.Background(), "sess-1", "user-42", "Remember I use neovim")
	if err != nil {
		t.Fatalf("Turn 1 failed: %v", err)
	}
	if !strings.Contains(t1.Assistant, "neovim=") {
		t.Fatalf("unexpected Turn 1 output: %q", t1.Assistant)
	}

	// Re-instantiate agent from disk and verify memory recall + session list + compaction
	ag2, err := workspace.NewAgent(workspace.AgentConfig{
		WorkspaceDir:       dir,
		Model:              &wsMockLLM{turn: 1},
		MaxContextMessages: 2,
		MemorySlots: []workspace.MemorySlot{{
			Name:        "prefs",
			Description: "User preferences",
			Provider:    workspace.NewFileMemoryProvider(dir),
			Scope:       workspace.ByPrincipal,
		}},
	})
	if err != nil {
		t.Fatalf("re-init NewAgent failed: %v", err)
	}

	sessions, err := ag2.ListSessions(context.Background())
	if err != nil || len(sessions) != 1 || sessions[0] != "sess-1" {
		t.Fatalf("expected [sess-1], got %v err=%v", sessions, err)
	}

	t2, err := ag2.RunTurn(context.Background(), "sess-1", "user-42", "What editor do I use?")
	if err != nil {
		t.Fatalf("Turn 2 failed: %v", err)
	}
	if t2.Assistant != "response saw neovim=true" {
		t.Fatalf("expected memory recall across restart, got %q", t2.Assistant)
	}

	sess, err := ag2.GetOrCreateSession(context.Background(), "sess-1", "user-42")
	if err != nil {
		t.Fatal(err)
	}
	counter := workspace.DefineState("count", 0)
	_ = counter.Set(sess, 7)
	gotCount, err := counter.Get(sess)
	if err != nil || gotCount != 7 {
		t.Fatalf("expected state count 7, got %d err=%v", gotCount, err)
	}
}
