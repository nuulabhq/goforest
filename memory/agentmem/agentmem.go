// Package agentmem connects long-term memory to Forest agents.
//
// Memory implements agent.Memory: it wraps the agent's short-term memory (a
// buffer by default), injects the long-term memories relevant to the current
// task as a system message, and stores every finished turn (task + final
// answer) in long-term memory in the background.
//
//	lt := memory.New(memory.Config{LLM: llm, Embedder: emb, Store: store})
//	mem, _ := agentmem.New(agentmem.Config{Memory: lt, Scope: memory.Scope{UserID: "alice"}})
//	a := agent.New(llm, reg, agent.WithMemory(mem))
//	res, err := mem.Run(ctx, a, "Plan my trip to Lisbon") // recall for this task, then run
//	_ = mem.Flush(ctx)                                     // wait for background writes (e.g. before exit)
package agentmem

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/agent"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/memory"
)

// Config configures the adapter.
type Config struct {
	// Memory is the long-term memory (native engine or Mem0). Required.
	Memory memory.Memory
	// Scope of the memories read and written. Required (non-empty).
	Scope memory.Scope
	// ShortTerm keeps the conversation. Default agent.NewBufferMemory(20).
	ShortTerm agent.Memory
	// Limit is how many memories are injected. Default 5.
	Limit int
	// Threshold drops weaker matches.
	Threshold float64
	// Infer is passed to Add (nil = the backend default).
	Infer *bool
	// Metadata is attached to stored turns.
	Metadata map[string]any
	// DisableRecall stops injecting memories; DisableStore stops writing turns.
	DisableRecall bool
	DisableStore  bool
	// Timeout bounds each background write and each recall made from Get
	// (which has no context). Default 60 s.
	Timeout time.Duration
	// Header introduces the injected memories.
	// Default "Relevant long-term memories about the user and past work:".
	Header string
	// OnError receives errors from recall and background writes. Default: ignored.
	OnError func(error)
}

// Memory is an agent.Memory backed by short-term and long-term memory.
type Memory struct {
	cfg Config

	mu          sync.Mutex
	primed      *recall // set by Prime, used by the next Get
	last        *recall // what the last Get injected
	pendingUser string  // task of the turn in progress

	wmu  sync.Mutex
	tail chan struct{} // completion of the last queued write
	wg   sync.WaitGroup
}

type recall struct {
	query string
	hits  []memory.Hit
}

var _ agent.Memory = (*Memory)(nil)

// New returns the adapter.
func New(cfg Config) (*Memory, error) {
	if cfg.Memory == nil {
		return nil, errors.New("agentmem: Config.Memory is required")
	}
	if cfg.Scope.IsZero() {
		return nil, errors.New("agentmem: Config.Scope must set user_id, agent_id, run_id or namespace")
	}
	if cfg.ShortTerm == nil {
		cfg.ShortTerm = agent.NewBufferMemory(20)
	}
	if cfg.Limit <= 0 {
		cfg.Limit = 5
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 60 * time.Second
	}
	if cfg.Header == "" {
		cfg.Header = "Relevant long-term memories about the user and past work:"
	}
	return &Memory{cfg: cfg}, nil
}

func (m *Memory) report(err error) {
	if err != nil && m.cfg.OnError != nil {
		m.cfg.OnError(err)
	}
}

func isObservation(msg core.Message) bool {
	return msg.Role == core.RoleUser && strings.HasPrefix(msg.Content, "Observation:")
}

// Prime searches long-term memory for query; the next Get injects the result.
// Call it with the task before agent.Run (or use Run).
func (m *Memory) Prime(ctx context.Context, query string) error {
	if m.cfg.DisableRecall || strings.TrimSpace(query) == "" {
		return nil
	}
	hits, err := m.search(ctx, query)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.primed = &recall{query: query, hits: hits}
	m.mu.Unlock()
	return nil
}

// Run primes recall with task and runs the agent (which must use m as its
// memory). A recall error is reported to OnError and does not stop the run.
func (m *Memory) Run(ctx context.Context, a *agent.Agent, task string) (*agent.RunResult, error) {
	m.report(m.Prime(ctx, task))
	return a.Run(ctx, task)
}

// Recall returns the memories the last Get injected.
func (m *Memory) Recall() []memory.Hit {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.last == nil {
		return nil
	}
	return append([]memory.Hit(nil), m.last.hits...)
}

func (m *Memory) search(ctx context.Context, query string) ([]memory.Hit, error) {
	return m.cfg.Memory.Search(ctx, memory.SearchRequest{Query: query, Scope: m.cfg.Scope, Limit: m.cfg.Limit, Threshold: m.cfg.Threshold})
}

// Add implements agent.Memory: it stores the message short-term and queues
// finished turns for long-term storage.
func (m *Memory) Add(msg core.Message) {
	m.cfg.ShortTerm.Add(msg)
	if m.cfg.DisableStore {
		return
	}
	switch {
	case msg.Role == core.RoleUser && !isObservation(msg):
		m.mu.Lock()
		prev := m.pendingUser
		m.pendingUser = msg.Content
		m.mu.Unlock()
		if prev != "" { // the previous turn never produced a final answer
			m.store([]memory.Message{{Role: "user", Content: prev}})
		}
	case msg.Role == core.RoleAssistant:
		answer, final := finalAnswer(msg.Content)
		if !final {
			return
		}
		m.mu.Lock()
		user := m.pendingUser
		m.pendingUser = ""
		m.mu.Unlock()
		var msgs []memory.Message
		if user != "" {
			msgs = append(msgs, memory.Message{Role: "user", Content: user})
		}
		if strings.TrimSpace(answer) != "" {
			msgs = append(msgs, memory.Message{Role: "assistant", Content: answer})
		}
		m.store(msgs)
	}
}

// finalAnswer extracts the answer of a ReAct "final_answer" action. Replies
// that are not JSON actions count as final answers; other actions do not.
func finalAnswer(content string) (string, bool) {
	var act struct {
		Action      string          `json:"action"`
		ActionInput json.RawMessage `json:"action_input"`
	}
	if err := memory.ParseJSON(content, &act); err != nil || act.Action == "" {
		return content, true
	}
	if act.Action != "final_answer" {
		return "", false
	}
	var s string
	if json.Unmarshal(act.ActionInput, &s) == nil {
		return s, true
	}
	return string(act.ActionInput), true
}

// store writes msgs in the background, in order.
func (m *Memory) store(msgs []memory.Message) {
	if len(msgs) == 0 {
		return
	}
	req := memory.AddRequest{Messages: msgs, Scope: m.cfg.Scope, Infer: m.cfg.Infer, Metadata: m.cfg.Metadata}
	m.wmu.Lock()
	prev := m.tail
	done := make(chan struct{})
	m.tail = done
	m.wg.Add(1)
	m.wmu.Unlock()
	go func() {
		defer m.wg.Done()
		defer close(done)
		if prev != nil {
			<-prev
		}
		ctx, cancel := context.WithTimeout(context.Background(), m.cfg.Timeout)
		defer cancel()
		_, err := m.cfg.Memory.Add(ctx, req)
		m.report(err)
	}()
}

// Flush stores the turn in progress (if any) and waits for queued writes.
func (m *Memory) Flush(ctx context.Context) error {
	m.mu.Lock()
	user := m.pendingUser
	m.pendingUser = ""
	m.mu.Unlock()
	if user != "" && !m.cfg.DisableStore {
		m.store([]memory.Message{{Role: "user", Content: user}})
	}
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Get implements agent.Memory: a system message with the relevant long-term
// memories (for the primed task, else the latest user message), followed by
// the short-term messages.
func (m *Memory) Get() []core.Message {
	short := m.cfg.ShortTerm.Get()
	r := m.currentRecall(short)
	if r == nil || len(r.hits) == 0 {
		return short
	}
	return append([]core.Message{{Role: core.RoleSystem, Content: m.format(r.hits)}}, short...)
}

func (m *Memory) currentRecall(short []core.Message) *recall {
	if m.cfg.DisableRecall {
		return nil
	}
	m.mu.Lock()
	r := m.primed
	m.primed = nil
	last := m.last
	m.mu.Unlock()
	if r == nil {
		query := ""
		for i := len(short) - 1; i >= 0; i-- {
			if short[i].Role == core.RoleUser && !isObservation(short[i]) {
				query = short[i].Content
				break
			}
		}
		if query == "" {
			return nil
		}
		if last != nil && last.query == query {
			r = last
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), m.cfg.Timeout)
			hits, err := m.search(ctx, query)
			cancel()
			if err != nil {
				m.report(err)
				return nil
			}
			r = &recall{query: query, hits: hits}
		}
	}
	m.mu.Lock()
	m.last = r
	m.mu.Unlock()
	return r
}

func (m *Memory) format(hits []memory.Hit) string {
	var sb strings.Builder
	sb.WriteString(m.cfg.Header)
	for _, h := range hits {
		sb.WriteString("\n- ")
		sb.WriteString(h.Text)
	}
	return sb.String()
}

// GetContext implements agent.Memory.
func (m *Memory) GetContext() string {
	var sb strings.Builder
	m.mu.Lock()
	last := m.last
	m.mu.Unlock()
	if last != nil && len(last.hits) > 0 {
		sb.WriteString(m.format(last.hits))
		sb.WriteString("\n\n")
	}
	sb.WriteString(m.cfg.ShortTerm.GetContext())
	return sb.String()
}

// GetSummary passes through the summary of a summarizing short-term memory.
func (m *Memory) GetSummary() string {
	if s, ok := m.cfg.ShortTerm.(interface{ GetSummary() string }); ok {
		return s.GetSummary()
	}
	return ""
}

// Clear implements agent.Memory. It clears the short-term conversation only;
// long-term memories are kept (use Memory.DeleteAll to erase them).
func (m *Memory) Clear() {
	m.cfg.ShortTerm.Clear()
	m.mu.Lock()
	m.primed, m.last, m.pendingUser = nil, nil, ""
	m.mu.Unlock()
}
