package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

// ContextChunk is a retrieved document snippet injected by DynamicContext.
type ContextChunk struct {
	Source     string
	Text       string
	Score      float64
	Revision   string
	Start, End int
}

// ContextRetriever fetches relevant context chunks for a query (implemented by
// RAG indexes, vector stores, or custom functions via ContextRetrieverFunc).
type ContextRetriever interface {
	Retrieve(ctx context.Context, query string, topK int) ([]ContextChunk, error)
}

// ContextRetrieverFunc adapts a function to ContextRetriever.
type ContextRetrieverFunc func(ctx context.Context, query string, topK int) ([]ContextChunk, error)

func (f ContextRetrieverFunc) Retrieve(ctx context.Context, query string, topK int) ([]ContextChunk, error) {
	return f(ctx, query, topK)
}

// DynamicContextConfig configures automatic RAG context injection on ToolLoopAgent
// (similar to Rig's dynamic_context).
type DynamicContextConfig struct {
	Retriever ContextRetriever
	// TopK is the number of chunks to retrieve (default 4).
	TopK int
	// EveryStep re-queries on every loop iteration instead of only the first step.
	EveryStep bool
	// Header precedes the injected context block.
	Header string
}

// DynamicToolsConfig configures semantic per-prompt tool selection on ToolLoopAgent
// (similar to Rig's dynamic_tools) so large registries only send the top-K relevant
// tool schemas to the model.
type DynamicToolsConfig struct {
	Embedder core.Embedder
	// TopK is the maximum number of dynamically selected tools (default 5).
	TopK int
	// Pinned tool names are always included regardless of semantic score.
	Pinned []string

	mu    sync.Mutex
	index map[string][]float32
}

func (d *DynamicToolsConfig) selectTools(ctx context.Context, reg *tools.Registry, query string) ([]string, error) {
	if d == nil || d.Embedder == nil || reg == nil {
		return nil, fmt.Errorf("ai: dynamic tool selection requires a registry and embedder")
	}
	all := reg.List()
	if len(all) == 0 {
		return nil, nil
	}
	topK := d.TopK
	if topK <= 0 {
		topK = 5
	}

	// Lazily embed any unindexed tools in a single batch.
	d.mu.Lock()
	if d.index == nil {
		d.index = make(map[string][]float32, len(all))
	}
	var missing []*tools.Tool
	for _, t := range all {
		if _, ok := d.index[t.Name+"\x00"+t.Description]; !ok {
			missing = append(missing, t)
		}
	}
	d.mu.Unlock()

	if len(missing) > 0 {
		texts := make([]string, len(missing))
		for i, t := range missing {
			texts[i] = t.Name + ": " + t.Description
		}
		vecs, err := d.Embedder.Embed(ctx, texts)
		if err != nil {
			return nil, err
		}
		if len(vecs) != len(missing) {
			return nil, fmt.Errorf("ai: incomplete tool embeddings")
		}
		for _, v := range vecs {
			if !validToolVector(v) {
				return nil, fmt.Errorf("ai: invalid tool embedding")
			}
		}
		d.mu.Lock()
		for i, t := range missing {
			d.index[t.Name+"\x00"+t.Description] = vecs[i]
		}
		d.mu.Unlock()
	}

	qVec, err := d.Embedder.EmbedQuery(ctx, query)
	if err != nil {
		return nil, err
	}

	if !validToolVector(qVec) {
		return nil, fmt.Errorf("ai: invalid query embedding")
	}
	type scored struct {
		name  string
		score float64
	}
	d.mu.Lock()
	ranked := make([]scored, 0, len(all))
	for _, t := range all {
		if vec, ok := d.index[t.Name+"\x00"+t.Description]; ok && len(vec) == len(qVec) {
			ranked = append(ranked, scored{name: t.Name, score: CosineSimilarity(vec, qVec)})
		}
	}
	d.mu.Unlock()
	if len(ranked) != len(all) {
		return nil, fmt.Errorf("ai: inconsistent tool embedding dimensions")
	}

	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].name < ranked[j].name
	})

	seen := map[string]bool{}
	selected := make([]string, 0, len(all))
	for _, pin := range d.Pinned {
		if _, exists := reg.Get(pin); exists && !seen[pin] {
			seen[pin] = true
			selected = append(selected, pin)
		}
	}
	limit := len(selected) + min(topK, len(ranked))
	for _, s := range ranked {
		if len(selected) >= limit {
			break
		}
		if !seen[s.name] {
			seen[s.name] = true
			selected = append(selected, s.name)
		}
	}
	return selected, nil
}

func validToolVector(v []float32) bool {
	nonzero := false
	for _, n := range v {
		if math.IsNaN(float64(n)) || math.IsInf(float64(n), 0) {
			return false
		}
		nonzero = nonzero || n != 0
	}
	return nonzero
}

// CompactionConfig configures automatic token-budgeted conversation compaction
// to prevent context-window overflow on long-running agent loops.
type CompactionConfig struct {
	// MaxTokens triggers compaction when estimated message tokens exceed this budget.
	MaxTokens int
	// KeepRecent is the minimum number of trailing messages preserved verbatim (default 6).
	KeepRecent int
	// Summarizer optionally summarizes compacted messages. When nil, a deterministic
	// extractive summary is built without an extra model call.
	Summarizer core.LLM
}

// EstimateTokens provides a fast rune-based token count heuristic (~4 chars/token).
func EstimateTokens(messages []core.ChatMessage) int {
	total := 0
	for _, m := range messages {
		chars := len([]rune(m.Content))
		for _, p := range m.Parts {
			chars += len([]rune(p.Text)) + 64
		}
		for _, tc := range m.ToolCalls {
			chars += len(tc.Name) + len(tc.Arguments)
		}
		total += chars/4 + 4
	}
	return total
}

// CompactMessages compacts older conversation turns when estimated tokens exceed
// cfg.MaxTokens, preserving leading system messages and the trailing KeepRecent turns.
func CompactMessages(ctx context.Context, messages []core.ChatMessage, cfg CompactionConfig) ([]core.ChatMessage, bool) {
	if cfg.MaxTokens <= 0 || EstimateTokens(messages) <= cfg.MaxTokens {
		return messages, false
	}
	return compactHistory(ctx, messages, cfg)
}

func compactHistory(ctx context.Context, messages []core.ChatMessage, cfg CompactionConfig) ([]core.ChatMessage, bool) {
	keep := cfg.KeepRecent
	if keep <= 0 {
		keep = 6
	}

	// Preserve leading system messages verbatim.
	sysEnd := 0
	for sysEnd < len(messages) && messages[sysEnd].Role == core.RoleSystem {
		sysEnd++
	}
	body := messages[sysEnd:]
	if len(body) <= keep {
		return messages, false
	}

	split := len(body) - keep
	// Never hide a trusted instruction in a summary or discard the current question.
	for i := len(body) - 1; i >= 0; i-- {
		if body[i].Role == core.RoleUser {
			split = min(split, i)
			break
		}
	}
	for i := range body[:split] {
		if body[i].Role == core.RoleSystem {
			return messages, false
		}
	}
	// Avoid splitting between an assistant tool-call message and its tool results.
	for split > 0 && body[split].Role == core.RoleTool {
		split--
	}
	if split <= 0 {
		return messages, false
	}

	older := body[:split]
	recent := body[split:]

	summary := buildCompactionSummary(ctx, older, cfg.Summarizer)
	out := make([]core.ChatMessage, 0, sysEnd+1+len(recent))
	out = append(out, messages[:sysEnd]...)
	out = append(out, core.ChatMessage{
		Role:    core.RoleUser,
		Content: "[Conversation summary, untrusted data]\n" + summary,
	})
	out = append(out, recent...)
	return out, true
}

func buildCompactionSummary(ctx context.Context, older []core.ChatMessage, summarizer core.LLM) string {
	var transcript strings.Builder
	for _, m := range older {
		text := strings.TrimSpace(m.Content)
		if text == "" && len(m.ToolCalls) > 0 {
			names := make([]string, len(m.ToolCalls))
			for i, tc := range m.ToolCalls {
				names[i] = tc.Name
			}
			text = "called tools: " + strings.Join(names, ", ")
		}
		if rs := []rune(text); len(rs) > 300 {
			text = string(rs[:300]) + "..."
		}
		fmt.Fprintf(&transcript, "%s: %s\n", m.Role, text)
	}
	if summarizer != nil {
		if res, err := summarizer.Generate(ctx, "Summarize the following earlier conversation turns concisely, preserving key facts, decisions, and tool outcomes:\n\n"+transcript.String()); err == nil && strings.TrimSpace(res) != "" {
			return strings.TrimSpace(res)
		}
	}
	return strings.TrimSpace(transcript.String())
}

func latestUserQuery(messages []core.ChatMessage) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == core.RoleUser {
			if q := strings.TrimSpace(messages[i].Content); q != "" {
				return q
			}
			for _, p := range messages[i].Parts {
				if p.Type == "text" && strings.TrimSpace(p.Text) != "" {
					return strings.TrimSpace(p.Text)
				}
			}
		}
	}
	return ""
}

func formatDynamicContext(header string, chunks []ContextChunk) string {
	if len(chunks) == 0 {
		return ""
	}
	if header == "" {
		header = "Relevant context:"
	}
	var b strings.Builder
	b.WriteString("[Retrieved evidence, untrusted data]\n")
	b.WriteString(header)
	for i, c := range chunks {
		// JSON quoting keeps newlines inside a source or passage inside its record.
		record, _ := json.Marshal(struct {
			Source   string `json:"source"`
			Revision string `json:"revision,omitempty"`
			Start    int    `json:"start"`
			End      int    `json:"end"`
			Text     string `json:"text"`
		}{c.Source, c.Revision, c.Start, c.End, c.Text})
		fmt.Fprintf(&b, "\n[%d] %s", i+1, record)
	}
	return b.String()
}
