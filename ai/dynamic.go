package ai

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

// ContextChunk is a retrieved document snippet injected by DynamicContext.
type ContextChunk struct {
	Source string
	Text   string
	Score  float64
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
		return nil, nil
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
		if _, ok := d.index[t.Name]; !ok {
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
		d.mu.Lock()
		for i, t := range missing {
			if i < len(vecs) {
				d.index[t.Name] = vecs[i]
			}
		}
		d.mu.Unlock()
	}

	qVec, err := d.Embedder.EmbedQuery(ctx, query)
	if err != nil {
		return nil, err
	}

	type scored struct {
		name  string
		score float64
	}
	d.mu.Lock()
	ranked := make([]scored, 0, len(all))
	for _, t := range all {
		if vec, ok := d.index[t.Name]; ok && len(vec) == len(qVec) {
			ranked = append(ranked, scored{name: t.Name, score: CosineSimilarity(vec, qVec)})
		}
	}
	d.mu.Unlock()

	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		return ranked[i].name < ranked[j].name
	})

	seen := map[string]bool{}
	selected := make([]string, 0, topK+len(d.Pinned))
	for _, pin := range d.Pinned {
		if _, exists := reg.Get(pin); exists && !seen[pin] {
			seen[pin] = true
			selected = append(selected, pin)
		}
	}
	for _, s := range ranked {
		if len(selected) >= topK+len(d.Pinned) {
			break
		}
		if !seen[s.name] {
			seen[s.name] = true
			selected = append(selected, s.name)
		}
	}
	return selected, nil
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
		Role:    core.RoleSystem,
		Content: "[Conversation summary]\n" + summary,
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
		if len(text) > 300 {
			text = text[:300] + "..."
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
	b.WriteString(header)
	for i, c := range chunks {
		b.WriteByte('\n')
		if c.Source != "" {
			fmt.Fprintf(&b, "[%d] (%s) %s", i+1, c.Source, strings.TrimSpace(c.Text))
		} else {
			fmt.Fprintf(&b, "[%d] %s", i+1, strings.TrimSpace(c.Text))
		}
	}
	return b.String()
}
