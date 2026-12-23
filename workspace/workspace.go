// Package workspace provides a filesystem-first durable agent runtime for Forest:
// AGENTS.md / agent/instructions.md, on-demand agent/skills/*.md, nested
// Session -> Turn -> Step durability, typed working state (DefineState),
// persistent MemorySlots (FileMemoryProvider, ByPrincipal scoping, slot__save/slot__remove),
// Connect token integration, and checkpoint compaction.
package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/connect"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

// ScopeFn resolves the storage scope key for a memory slot (e.g. ByPrincipal or GlobalScope).
type ScopeFn func(principal string) string

// ByPrincipal scopes memory entries to the verified caller/principal ID.
func ByPrincipal(principal string) string {
	if strings.TrimSpace(principal) == "" {
		return "anonymous"
	}
	return "principal:" + principal
}

// GlobalScope shares memory entries across all callers.
func GlobalScope(string) string { return "global" }

// MemoryEntry represents one remembered item in a MemorySlot.
type MemoryEntry struct {
	Key       string    `json:"key"`
	Value     string    `json:"value"`
	UpdatedAt time.Time `json:"updated_at"`
}

// MemoryProvider stores and recalls long-term memory entries across sessions.
type MemoryProvider interface {
	Recall(ctx context.Context, slotName, scopeKey, query string) ([]MemoryEntry, error)
	Save(ctx context.Context, slotName, scopeKey, key, value string) error
	Remove(ctx context.Context, slotName, scopeKey, key string) error
}

// FileMemoryProvider persists memory slots to JSON files under RootDir/.forest/memory/.
type FileMemoryProvider struct {
	mu      sync.Mutex
	rootDir string
}

// NewFileMemoryProvider creates a filesystem-backed MemoryProvider.
func NewFileMemoryProvider(rootDir string) *FileMemoryProvider {
	return &FileMemoryProvider{rootDir: rootDir}
}

func (f *FileMemoryProvider) filePath(slotName, scopeKey string) string {
	safeScope := strings.NewReplacer("/", "_", ":", "_", "..", "_").Replace(scopeKey)
	safeSlot := strings.NewReplacer("/", "_", "..", "_").Replace(slotName)
	return filepath.Join(f.rootDir, ".forest", "memory", safeSlot, safeScope+".json")
}

func (f *FileMemoryProvider) loadLocked(path string) (map[string]MemoryEntry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return make(map[string]MemoryEntry), nil
		}
		return nil, err
	}
	var entries map[string]MemoryEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		// Never treat a damaged file as empty: the next Save would erase it.
		return nil, fmt.Errorf("workspace: memory file %s is corrupt: %w", path, err)
	}
	if entries == nil {
		entries = make(map[string]MemoryEntry)
	}
	return entries, nil
}

func (f *FileMemoryProvider) saveLocked(path string, entries map[string]MemoryEntry) error {
	data, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, data, 0o644)
}

// writeFileAtomic writes data to a temp file in the same directory and
// renames it over path, so readers never see a partially written file.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

func (f *FileMemoryProvider) Recall(ctx context.Context, slotName, scopeKey, query string) ([]MemoryEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	entries, err := f.loadLocked(f.filePath(slotName, scopeKey))
	if err != nil {
		return nil, err
	}
	out := make([]MemoryEntry, 0, len(entries))
	q := strings.ToLower(strings.TrimSpace(query))
	for _, e := range entries {
		if q == "" || strings.Contains(strings.ToLower(e.Key+" "+e.Value), q) {
			out = append(out, e)
		}
	}
	if len(out) == 0 && len(entries) > 0 {
		for _, e := range entries {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (f *FileMemoryProvider) Save(ctx context.Context, slotName, scopeKey, key, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.filePath(slotName, scopeKey)
	entries, err := f.loadLocked(p)
	if err != nil {
		return err
	}
	entries[key] = MemoryEntry{Key: key, Value: value, UpdatedAt: time.Now()}
	return f.saveLocked(p, entries)
}

func (f *FileMemoryProvider) Remove(ctx context.Context, slotName, scopeKey, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.filePath(slotName, scopeKey)
	entries, err := f.loadLocked(p)
	if err != nil {
		return err
	}
	delete(entries, key)
	return f.saveLocked(p, entries)
}

// MemorySlot configures a named persistent memory slot.
type MemorySlot struct {
	Name        string
	Description string
	Provider    MemoryProvider
	Scope       ScopeFn
}

// TurnRecord records a single user turn and its step checkpoints inside a Session.
type TurnRecord struct {
	Index       int             `json:"index"`
	Principal   string          `json:"principal,omitempty"`
	UserMessage string          `json:"user_message"`
	Assistant   string          `json:"assistant"`
	Steps       []ai.StepResult `json:"steps,omitempty"`
	Usage       core.Usage      `json:"usage,omitempty"`
	StartedAt   time.Time       `json:"started_at"`
	CompletedAt time.Time       `json:"completed_at"`
}

// Session represents a durable conversation surviving restarts and redeploys.
type Session struct {
	mu        sync.RWMutex
	ID        string                     `json:"id"`
	Principal string                     `json:"principal,omitempty"`
	History   []core.ChatMessage         `json:"history"`
	Summary   string                     `json:"summary,omitempty"`
	Turns     []TurnRecord               `json:"turns"`
	State     map[string]json.RawMessage `json:"state"`
	CreatedAt time.Time                  `json:"created_at"`
	UpdatedAt time.Time                  `json:"updated_at"`
}

// StateSlot provides typed per-session working state.
type StateSlot[T any] struct {
	key          string
	defaultValue T
}

// DefineState declares a typed working state accessor for a Session.
func DefineState[T any](key string, defaultVal T) *StateSlot[T] {
	return &StateSlot[T]{key: key, defaultValue: defaultVal}
}

// Get reads the typed state value from the session (or defaultValue if unset).
func (s *StateSlot[T]) Get(sess *Session) (T, error) {
	sess.mu.RLock()
	raw, ok := sess.State[s.key]
	sess.mu.RUnlock()
	if !ok {
		return s.defaultValue, nil
	}
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return s.defaultValue, err
	}
	return v, nil
}

// Set updates the typed state value on the session.
func (s *StateSlot[T]) Set(sess *Session, val T) error {
	raw, err := json.Marshal(val)
	if err != nil {
		return err
	}
	sess.mu.Lock()
	if sess.State == nil {
		sess.State = make(map[string]json.RawMessage)
	}
	sess.State[s.key] = raw
	sess.UpdatedAt = time.Now()
	sess.mu.Unlock()
	return nil
}

// ErrSessionNotFound is returned (wrapped) by SessionStore.Load when a
// session does not exist. FileSessionStore's error also matches
// fs.ErrNotExist.
var ErrSessionNotFound = errors.New("workspace: session not found")

type sessionNotFoundError struct{ id string }

func (e *sessionNotFoundError) Error() string {
	return fmt.Sprintf("workspace: session %q not found", e.id)
}
func (e *sessionNotFoundError) Is(target error) bool {
	return target == ErrSessionNotFound || target == fs.ErrNotExist
}

// IsSessionNotFound reports whether err means the session does not exist
// (ErrSessionNotFound or fs.ErrNotExist).
func IsSessionNotFound(err error) bool {
	return errors.Is(err, ErrSessionNotFound) || errors.Is(err, fs.ErrNotExist)
}

// SessionStore persists, loads, and lists durable Sessions. Load must
// return an error matching ErrSessionNotFound (or fs.ErrNotExist) for a
// missing session; any other error is treated as a failure, not as "new".
type SessionStore interface {
	Load(ctx context.Context, sessionID string) (*Session, error)
	Save(ctx context.Context, session *Session) error
	List(ctx context.Context) ([]string, error)
}

// FileSessionStore persists sessions under <Workspace>/.forest/sessions/<id>.json.
type FileSessionStore struct {
	mu  sync.Mutex
	dir string
}

// NewFileSessionStore creates a filesystem SessionStore.
func NewFileSessionStore(workspaceDir string) *FileSessionStore {
	return &FileSessionStore{dir: filepath.Join(workspaceDir, ".forest", "sessions")}
}

func (s *FileSessionStore) path(id string) string {
	safe := strings.NewReplacer("/", "_", "..", "_").Replace(id)
	return filepath.Join(s.dir, safe+".json")
}

func (s *FileSessionStore) Load(ctx context.Context, id string) (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(s.path(id))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, &sessionNotFoundError{id: id}
		}
		return nil, err
	}
	var sess Session
	if err := json.Unmarshal(data, &sess); err != nil {
		return nil, fmt.Errorf("workspace: session file %s is corrupt: %w", s.path(id), err)
	}
	if sess.State == nil {
		sess.State = make(map[string]json.RawMessage)
	}
	return &sess, nil
}

func (s *FileSessionStore) Save(ctx context.Context, sess *Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dir, 0755); err != nil {
		return err
	}
	sess.mu.RLock()
	data, err := json.MarshalIndent(sess, "", "  ")
	sess.mu.RUnlock()
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path(sess.ID), data, 0o644)
}

func (s *FileSessionStore) List(ctx context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") && !strings.HasPrefix(e.Name(), ".") {
			ids = append(ids, strings.TrimSuffix(e.Name(), ".json"))
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// AgentConfig configures a filesystem-first durable Workspace Agent.
type AgentConfig struct {
	WorkspaceDir       string
	Model              core.LLM
	Instructions       string
	Tools              *tools.Registry
	MemorySlots        []MemorySlot
	Store              SessionStore
	ConnectManager     *connect.Manager
	ProjectID          string
	Environment        string
	MaxContextMessages int
	EnableBuiltinBash  bool
}

// Agent is a durable filesystem-first agent runtime for Forest.
type Agent struct {
	cfg          AgentConfig
	instructions string
	skills       map[string]string
	tools        *tools.Registry
	store        SessionStore

	locksMu      sync.Mutex
	sessionLocks map[string]*sessionLock
}

type sessionLock struct {
	mu   sync.Mutex
	refs int
}

// lockSession serializes work on one session ID within this Agent and
// returns the unlock function.
func (a *Agent) lockSession(id string) func() {
	a.locksMu.Lock()
	if a.sessionLocks == nil {
		a.sessionLocks = make(map[string]*sessionLock)
	}
	l := a.sessionLocks[id]
	if l == nil {
		l = &sessionLock{}
		a.sessionLocks[id] = l
	}
	l.refs++
	a.locksMu.Unlock()

	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		a.locksMu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(a.sessionLocks, id)
		}
		a.locksMu.Unlock()
	}
}

// NewAgent initializes a Workspace Agent, loading AGENTS.md, agent/instructions.md,
// and agent/skills/*.md from WorkspaceDir if present.
func NewAgent(cfg AgentConfig) (*Agent, error) {
	if cfg.Model == nil {
		return nil, fmt.Errorf("workspace: model is required")
	}
	if cfg.WorkspaceDir == "" {
		cfg.WorkspaceDir = "."
	}
	if cfg.MaxContextMessages <= 0 {
		cfg.MaxContextMessages = 30
	}
	if cfg.Store == nil {
		cfg.Store = NewFileSessionStore(cfg.WorkspaceDir)
	}

	reg := tools.NewRegistry()
	if cfg.EnableBuiltinBash {
		shellCfg := tools.DefaultShellConfig()
		shellCfg.WorkingDir = cfg.WorkspaceDir
		tools.ShellToolkit(shellCfg).RegisterTo(reg)
	}
	if cfg.Tools != nil {
		// Custom tools override built-in tools of the same name.
		merged := tools.NewRegistry()
		customSet := make(map[string]bool)
		for _, t := range cfg.Tools.List() {
			customSet[t.Name] = true
			_ = merged.Register(t)
		}
		for _, t := range reg.List() {
			if !customSet[t.Name] {
				_ = merged.Register(t)
			}
		}
		reg = merged
	}

	instructions := loadWorkspaceInstructions(cfg.WorkspaceDir, cfg.Instructions)
	skills := loadWorkspaceSkills(cfg.WorkspaceDir)

	ag := &Agent{
		cfg:          cfg,
		instructions: instructions,
		skills:       skills,
		tools:        reg,
		store:        cfg.Store,
	}

	if len(skills) > 0 {
		_ = ag.tools.Register(tools.Build("load_skill").
			Description("Load the full markdown guide for an available skill by name").
			Param("name", "string", "Skill name").
			Handler(func(ctx context.Context, input string) (string, error) {
				var p struct {
					Name string `json:"name"`
				}
				if err := json.Unmarshal([]byte(input), &p); err != nil {
					p.Name = strings.TrimSpace(input)
				}
				doc, ok := ag.skills[p.Name]
				if !ok {
					return "", fmt.Errorf("unknown skill: %s", p.Name)
				}
				return doc, nil
			}).Create())
	}

	return ag, nil
}

// Instructions returns the loaded system instructions.
func (a *Agent) Instructions() string { return a.instructions }

// Skills returns loaded procedural skills keyed by skill name.
func (a *Agent) Skills() map[string]string {
	out := make(map[string]string, len(a.skills))
	for k, v := range a.skills {
		out[k] = v
	}
	return out
}

// ListSessions returns all persisted session IDs.
func (a *Agent) ListSessions(ctx context.Context) ([]string, error) {
	return a.store.List(ctx)
}

// LoadSession loads an existing durable session without creating a new one.
func (a *Agent) LoadSession(ctx context.Context, sessionID string) (*Session, error) {
	return a.store.Load(ctx, sessionID)
}

// RecallMemory queries a configured MemorySlot (or the default FileMemoryProvider) for a principal.
func (a *Agent) RecallMemory(ctx context.Context, slotName, principal, query string) ([]MemoryEntry, error) {
	prov, scopeKey := a.resolveMemorySlot(slotName, principal)
	return prov.Recall(ctx, slotName, scopeKey, query)
}

// SaveMemory saves a key/value entry into a configured MemorySlot (or default FileMemoryProvider).
func (a *Agent) SaveMemory(ctx context.Context, slotName, principal, key, value string) error {
	prov, scopeKey := a.resolveMemorySlot(slotName, principal)
	return prov.Save(ctx, slotName, scopeKey, key, value)
}

// RemoveMemory removes a key from a configured MemorySlot.
func (a *Agent) RemoveMemory(ctx context.Context, slotName, principal, key string) error {
	prov, scopeKey := a.resolveMemorySlot(slotName, principal)
	return prov.Remove(ctx, slotName, scopeKey, key)
}

func (a *Agent) resolveMemorySlot(slotName, principal string) (MemoryProvider, string) {
	for _, slot := range a.cfg.MemorySlots {
		if slot.Name == slotName {
			prov := slot.Provider
			if prov == nil {
				prov = NewFileMemoryProvider(a.cfg.WorkspaceDir)
			}
			scopeFn := slot.Scope
			if scopeFn == nil {
				scopeFn = ByPrincipal
			}
			return prov, scopeFn(principal)
		}
	}
	return NewFileMemoryProvider(a.cfg.WorkspaceDir), ByPrincipal(principal)
}

// GetOrCreateSession loads an existing durable session or initializes a new
// one. A new session is created only when the store reports it does not
// exist; any other load error (for example a corrupt session file) is
// returned and the stored data is left untouched.
func (a *Agent) GetOrCreateSession(ctx context.Context, sessionID, principal string) (*Session, error) {
	unlock := a.lockSession(sessionID)
	defer unlock()
	return a.getOrCreateSession(ctx, sessionID, principal)
}

func (a *Agent) getOrCreateSession(ctx context.Context, sessionID, principal string) (*Session, error) {
	sess, err := a.store.Load(ctx, sessionID)
	if err == nil {
		return sess, nil
	}
	if !IsSessionNotFound(err) {
		return nil, fmt.Errorf("workspace: load session %q: %w", sessionID, err)
	}
	now := time.Now()
	sess = &Session{
		ID:        sessionID,
		Principal: principal,
		History:   make([]core.ChatMessage, 0),
		Turns:     make([]TurnRecord, 0),
		State:     make(map[string]json.RawMessage),
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := a.store.Save(ctx, sess); err != nil {
		return nil, err
	}
	return sess, nil
}

// RunTurn executes one durable turn on the given session (loading/persisting state,
// recalling/saving MemorySlots, injecting Connect token tools if configured,
// running ToolLoopAgent, and compacting history).
//
// Turns on the same session ID are serialized within this Agent (a second
// RunTurn waits for the first to be saved), so concurrent calls never lose
// each other's history. A memory slot that cannot be recalled (for example a
// corrupt memory file) fails the turn.
func (a *Agent) RunTurn(ctx context.Context, sessionID, principal, message string) (*TurnRecord, error) {
	unlock := a.lockSession(sessionID)
	defer unlock()

	sess, err := a.getOrCreateSession(ctx, sessionID, principal)
	if err != nil {
		return nil, err
	}

	started := time.Now()
	turnTools := tools.NewRegistry()
	for _, t := range a.tools.List() {
		_ = turnTools.Register(t)
	}

	// turn.started: Recall memory slots and register slot__save / slot__remove tools.
	var memoryContext strings.Builder
	for _, slot := range a.cfg.MemorySlots {
		provider := slot.Provider
		if provider == nil {
			provider = NewFileMemoryProvider(a.cfg.WorkspaceDir)
		}
		scopeFn := slot.Scope
		if scopeFn == nil {
			scopeFn = ByPrincipal
		}
		scopeKey := scopeFn(principal)

		entries, err := provider.Recall(ctx, slot.Name, scopeKey, message)
		if err != nil {
			return nil, fmt.Errorf("workspace: recall memory slot %q: %w", slot.Name, err)
		}
		if len(entries) > 0 {
			memoryContext.WriteString(fmt.Sprintf("<memory_slot name=%q description=%q>\n", slot.Name, slot.Description))
			for _, e := range entries {
				memoryContext.WriteString(fmt.Sprintf("- %s: %s\n", e.Key, e.Value))
			}
			memoryContext.WriteString("</memory_slot>\n")
		}

		sName, sKey, prov := slot.Name, scopeKey, provider
		_ = turnTools.Register(tools.Build(sName+"__save").
			Description("Save a persistent fact or preference into memory slot "+sName).
			Param("key", "string", "Fact key").
			Param("value", "string", "Fact value").
			Handler(func(ctx context.Context, input string) (string, error) {
				var p struct {
					Key   string `json:"key"`
					Value string `json:"value"`
				}
				if err := json.Unmarshal([]byte(input), &p); err != nil {
					return "", err
				}
				if err := prov.Save(ctx, sName, sKey, p.Key, p.Value); err != nil {
					return "", err
				}
				return "saved " + p.Key, nil
			}).Create())

		_ = turnTools.Register(tools.Build(sName+"__remove").
			Description("Remove a fact from memory slot "+sName).
			Param("key", "string", "Fact key").
			Handler(func(ctx context.Context, input string) (string, error) {
				var p struct {
					Key string `json:"key"`
				}
				if err := json.Unmarshal([]byte(input), &p); err != nil {
					return "", err
				}
				if err := prov.Remove(ctx, sName, sKey, p.Key); err != nil {
					return "", err
				}
				return "removed " + p.Key, nil
			}).Create())
	}

	if a.cfg.ConnectManager != nil {
		mgr := a.cfg.ConnectManager
		proj := a.cfg.ProjectID
		env := a.cfg.Environment
		_ = turnTools.Register(tools.Build("connect_get_token").
			Description("Obtain a short-lived scoped runtime credential for a configured connector").
			Param("connector", "string", "Connector reference (e.g. github/acme-gh)").
			Handler(func(ctx context.Context, input string) (string, error) {
				var p struct {
					Connector string `json:"connector"`
				}
				if err := json.Unmarshal([]byte(input), &p); err != nil {
					p.Connector = strings.TrimSpace(input)
				}
				sub := connect.Subject{Type: "app"}
				if principal != "" {
					sub = connect.Subject{Type: "user", ID: principal}
				}
				tok, err := mgr.GetToken(ctx, p.Connector, connect.TokenRequest{
					Subject:     sub,
					ProjectID:   proj,
					Environment: env,
				})
				if err != nil {
					return "", err
				}
				b, _ := json.Marshal(tok)
				return string(b), nil
			}).Create())
	}

	sess.mu.RLock()
	msgs := append([]core.ChatMessage(nil), sess.History...)
	summary := sess.Summary
	sess.mu.RUnlock()

	if summary != "" {
		msgs = append([]core.ChatMessage{{
			Role:    core.RoleSystem,
			Content: "Previous session summary:\n" + summary,
		}}, msgs...)
	}
	if memoryContext.Len() > 0 {
		msgs = append(msgs, core.ChatMessage{
			Role:    core.RoleUser,
			Content: "Recalled memory context:\n" + memoryContext.String(),
		})
	}
	msgs = append(msgs, core.ChatMessage{
		Role:    core.RoleUser,
		Content: message,
	})

	sysInstructions := a.instructions
	if len(a.skills) > 0 {
		names := make([]string, 0, len(a.skills))
		for name := range a.skills {
			names = append(names, name)
		}
		sort.Strings(names)
		sysInstructions += "\n\nAvailable Skills (call load_skill to read): " + strings.Join(names, ", ")
	}

	loopAgent := ai.NewToolLoopAgent(ai.ToolLoopConfig{
		Model:        a.cfg.Model,
		Instructions: sysInstructions,
		Tools:        turnTools,
	})

	loopRes, err := loopAgent.GenerateMessages(ctx, msgs)
	if err != nil {
		return nil, err
	}

	turn := TurnRecord{
		Index:       len(sess.Turns) + 1,
		Principal:   principal,
		UserMessage: message,
		Assistant:   loopRes.Text,
		Steps:       loopRes.Steps,
		Usage:       loopRes.Usage,
		StartedAt:   started,
		CompletedAt: time.Now(),
	}

	sess.mu.Lock()
	sess.History = append(sess.History,
		core.ChatMessage{Role: core.RoleUser, Content: message},
		core.ChatMessage{Role: core.RoleAssistant, Content: loopRes.Text},
	)
	sess.Turns = append(sess.Turns, turn)
	sess.UpdatedAt = time.Now()
	needsCompact := len(sess.History) > a.cfg.MaxContextMessages
	sess.mu.Unlock()

	if needsCompact {
		a.compactSession(ctx, sess)
	}

	if err := a.store.Save(ctx, sess); err != nil {
		return nil, err
	}
	return &turn, nil
}

func (a *Agent) compactSession(ctx context.Context, sess *Session) {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if len(sess.History) <= a.cfg.MaxContextMessages {
		return
	}
	keep := a.cfg.MaxContextMessages / 2
	if keep < 4 {
		keep = 4
	}
	cut := len(sess.History) - keep
	if cut <= 0 {
		return
	}
	var sb strings.Builder
	if sess.Summary != "" {
		sb.WriteString(sess.Summary + "\n")
	}
	for _, m := range sess.History[:cut] {
		sb.WriteString(fmt.Sprintf("%s: %s\n", m.Role, m.Content))
	}
	summaryText, err := a.cfg.Model.Generate(ctx, "Summarize concisely for session continuity:\n\n"+sb.String())
	if err == nil && strings.TrimSpace(summaryText) != "" {
		sess.Summary = summaryText
	} else {
		sess.Summary = sb.String()
	}
	sess.History = append([]core.ChatMessage(nil), sess.History[cut:]...)
}

func loadWorkspaceInstructions(root, fallback string) string {
	var parts []string
	for _, rel := range []string{"AGENTS.md", filepath.Join("agent", "instructions.md")} {
		if data, err := os.ReadFile(filepath.Join(root, rel)); err == nil {
			txt := strings.TrimSpace(string(data))
			if txt != "" {
				parts = append(parts, txt)
			}
		}
	}
	if strings.TrimSpace(fallback) != "" {
		parts = append(parts, strings.TrimSpace(fallback))
	}
	return strings.Join(parts, "\n\n")
}

func loadWorkspaceSkills(root string) map[string]string {
	skills := make(map[string]string)
	dir := filepath.Join(root, "agent", "skills")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return skills
	}
	for _, e := range entries {
		// Skip directories, non-markdown files and dotfiles (including
		// macOS AppleDouble "._name.md" files on exFAT/FAT volumes).
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if !e.Type().IsRegular() && e.Type()&fs.ModeSymlink == 0 {
			continue
		}
		if data, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil {
			name := strings.TrimSuffix(e.Name(), ".md")
			skills[name] = strings.TrimSpace(string(data))
		}
	}
	return skills
}
