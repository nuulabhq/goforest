// Package memory is Forest's long-term memory system.
//
// A Memory stores facts, preferences and other durable knowledge about users,
// agents and runs, and retrieves the relevant ones later. Two backends share
// the Memory interface:
//
//   - the native engine (New), written in pure Go: an LLM extracts atomic facts
//     from messages and reconciles each one with similar existing memories
//     (ADD / UPDATE / INVALIDATE / NOOP); superseded memories are kept with a
//     validity interval so history and point-in-time queries work; search is
//     hybrid (vector + keyword, fused with reciprocal rank fusion) and weighted
//     by recency and importance. Storage is pluggable (Store): in-memory, a
//     JSON file, or Postgres + pgvector (package pgstore).
//   - an adapter for a Mem0 server or the Mem0 platform (package mem0).
//
// Handler exposes any Memory as a REST API, package memtools exposes it as
// MCP/toolhub tools, and packages agentmem and wsmem plug it into Forest agents
// and workspaces.
package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Memory is the long-term memory interface implemented by the native engine
// and by the Mem0 adapter.
type Memory interface {
	// Add extracts memories from messages (or stores them verbatim when
	// inference is off) and reconciles them with what is already stored.
	Add(ctx context.Context, req AddRequest) (*AddResult, error)
	// Search returns the memories most relevant to a query.
	Search(ctx context.Context, req SearchRequest) ([]Hit, error)
	// Get returns one memory by ID, current or not.
	Get(ctx context.Context, id string) (*Item, error)
	// List returns memories matching a filter, newest first.
	List(ctx context.Context, req ListRequest) ([]Item, error)
	// Update replaces the text (when text is non-empty) and the metadata (when
	// metadata is non-nil) of a current memory. The native engine keeps the
	// previous text as a superseded version.
	Update(ctx context.Context, id, text string, metadata map[string]any) (*Item, error)
	// Delete permanently removes a memory, its earlier versions and its history.
	Delete(ctx context.Context, id string) error
	// History returns the change events of a memory, oldest first.
	History(ctx context.Context, id string) ([]Event, error)
	// DeleteAll permanently removes every memory in a scope. The scope must
	// not be empty.
	DeleteAll(ctx context.Context, scope Scope) error
}

// Scope partitions memories. Each non-empty field must match exactly; empty
// fields match anything. RunID is the session or run identifier.
type Scope struct {
	UserID    string `json:"user_id,omitempty"`
	AgentID   string `json:"agent_id,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	Namespace string `json:"namespace,omitempty"`
}

// IsZero reports whether no scope field is set.
func (s Scope) IsZero() bool {
	return s.UserID == "" && s.AgentID == "" && s.RunID == "" && s.Namespace == ""
}

// Contains reports whether item scope t falls inside s (every non-empty field
// of s equals the same field of t).
func (s Scope) Contains(t Scope) bool {
	return (s.UserID == "" || s.UserID == t.UserID) &&
		(s.AgentID == "" || s.AgentID == t.AgentID) &&
		(s.RunID == "" || s.RunID == t.RunID) &&
		(s.Namespace == "" || s.Namespace == t.Namespace)
}

// String renders the scope for logs and lock keys.
func (s Scope) String() string {
	return "user=" + s.UserID + "|agent=" + s.AgentID + "|run=" + s.RunID + "|ns=" + s.Namespace
}

// Item is one memory.
type Item struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	Scope
	Categories []string       `json:"categories,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	// Importance in [0,1]; the extractor sets it, raw adds default to 0.5.
	Importance float64 `json:"importance"`
	// Hash is a digest of the normalized text, used to drop exact duplicates.
	Hash string `json:"hash,omitempty"`
	// Embedding is the vector of Text, when an embedder is configured. It is
	// never serialized in API responses.
	Embedding []float32 `json:"-"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// ValidFrom is when the memory became true; ValidTo is when it stopped
	// being true (nil while current).
	ValidFrom time.Time  `json:"valid_from"`
	ValidTo   *time.Time `json:"valid_to,omitempty"`
	// SupersededBy is the ID of the memory that replaced this one: a newer
	// fact that invalidated it, or the live memory an archived version
	// belongs to.
	SupersededBy string `json:"superseded_by,omitempty"`
	// VersionOf is set on archived versions: the ID of the memory they are an
	// earlier version of.
	VersionOf string `json:"version_of,omitempty"`
	// Version counts text revisions of a live memory, starting at 1.
	Version int `json:"version"`
}

// Current reports whether the memory is still valid.
func (it *Item) Current() bool { return it.ValidTo == nil }

// ValidAt reports whether the memory was valid at t.
func (it *Item) ValidAt(t time.Time) bool {
	return !it.ValidFrom.After(t) && (it.ValidTo == nil || it.ValidTo.After(t))
}

// Clone returns a deep copy.
func (it Item) Clone() Item {
	out := it
	if it.Categories != nil {
		out.Categories = append([]string(nil), it.Categories...)
	}
	if it.Metadata != nil {
		out.Metadata = make(map[string]any, len(it.Metadata))
		for k, v := range it.Metadata {
			out.Metadata[k] = v
		}
	}
	if it.Embedding != nil {
		out.Embedding = append([]float32(nil), it.Embedding...)
	}
	if it.ValidTo != nil {
		t := *it.ValidTo
		out.ValidTo = &t
	}
	return out
}

// Hit is a search result.
type Hit struct {
	Item
	// Score is the final ranking score in [0,1]: fused relevance weighted by
	// recency and importance.
	Score float64 `json:"score"`
	// VectorScore is the cosine similarity (0 when not a vector match).
	VectorScore float64 `json:"vector_score,omitempty"`
	// KeywordScore is the BM25-style keyword score (0 when not a keyword match).
	KeywordScore float64 `json:"keyword_score,omitempty"`
}

// EventType is the kind of change recorded in a memory's history.
type EventType string

const (
	EventAdd        EventType = "ADD"
	EventUpdate     EventType = "UPDATE"
	EventInvalidate EventType = "INVALIDATE"
	EventDelete     EventType = "DELETE"
	EventNoop       EventType = "NOOP"
)

// Event is one entry in a memory's history.
type Event struct {
	ID       string    `json:"id"`
	MemoryID string    `json:"memory_id"`
	Type     EventType `json:"event"`
	OldText  string    `json:"old_text,omitempty"`
	NewText  string    `json:"new_text,omitempty"`
	// RelatedID links the other memory involved: the archived version created
	// by an UPDATE, or the memory that replaced an invalidated one.
	RelatedID string    `json:"related_id,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// Message is a chat message given to Add.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// AddRequest asks a Memory to remember something.
type AddRequest struct {
	// Messages to learn from. Text is a shorthand for a single user message.
	Messages []Message `json:"messages,omitempty"`
	Text     string    `json:"text,omitempty"`
	Scope
	Metadata   map[string]any `json:"metadata,omitempty"`
	Categories []string       `json:"categories,omitempty"`
	// Infer runs LLM extraction and reconciliation. When nil it defaults to
	// true if the backend has an LLM and false otherwise. With Infer false
	// each user/assistant message is stored verbatim (exact duplicates are
	// skipped).
	Infer *bool `json:"infer,omitempty"`
	// Importance for verbatim adds, in [0,1]. Default 0.5.
	Importance float64 `json:"importance,omitempty"`
	// ValidFrom backdates when the added facts became true. Default now.
	ValidFrom *time.Time `json:"valid_from,omitempty"`
	// Instructions are extra guidance appended to the extraction prompt
	// (e.g. "only remember dietary preferences").
	Instructions string `json:"instructions,omitempty"`
}

// AllMessages returns Messages plus Text as a trailing user message.
func (r AddRequest) AllMessages() []Message {
	msgs := append([]Message(nil), r.Messages...)
	if strings.TrimSpace(r.Text) != "" {
		msgs = append(msgs, Message{Role: "user", Content: r.Text})
	}
	return msgs
}

// Bool returns a pointer to b, for AddRequest.Infer.
func Bool(b bool) *bool { return &b }

// Change describes what Add did with one memory.
type Change struct {
	ID    string    `json:"id"`
	Text  string    `json:"text"`
	Event EventType `json:"event"`
	// PreviousText is the old text of an updated or invalidated memory.
	PreviousText string `json:"previous_text,omitempty"`
	// SupersededBy is set on INVALIDATE: the new memory that replaced it.
	SupersededBy string `json:"superseded_by,omitempty"`
}

// AddResult lists the changes made by Add.
type AddResult struct {
	Results []Change `json:"results"`
	// EventID and Status are set by asynchronous backends (the Mem0
	// platform queues inferred adds: Status "PENDING", Results empty).
	EventID string `json:"event_id,omitempty"`
	Status  string `json:"status,omitempty"`
}

// SearchRequest asks for the memories most relevant to Query.
type SearchRequest struct {
	Query string `json:"query"`
	Scope
	// Limit is the maximum number of hits. Default 10.
	Limit int `json:"limit,omitempty"`
	// Threshold drops hits whose Score is below it.
	Threshold float64 `json:"threshold,omitempty"`
	// Filters require exact top-level metadata matches.
	Filters map[string]any `json:"filters,omitempty"`
	// Categories keeps memories with at least one of these categories.
	Categories []string `json:"categories,omitempty"`
	// AsOf searches the memories that were valid at that time instead of the
	// current ones.
	AsOf *time.Time `json:"as_of,omitempty"`
	// IncludeInvalid searches current and superseded memories alike.
	IncludeInvalid bool `json:"include_invalid,omitempty"`
}

// ListRequest selects memories without a query.
type ListRequest struct {
	Scope
	Filters        map[string]any `json:"filters,omitempty"`
	Categories     []string       `json:"categories,omitempty"`
	AsOf           *time.Time     `json:"as_of,omitempty"`
	IncludeInvalid bool           `json:"include_invalid,omitempty"`
	// Limit defaults to 100; Offset skips that many results.
	Limit  int `json:"limit,omitempty"`
	Offset int `json:"offset,omitempty"`
}

// Errors returned by Memory implementations. Test with errors.Is.
var (
	ErrNotFound = errors.New("memory: not found")
	ErrInvalid  = errors.New("memory: invalid request")
	ErrNoLLM    = errors.New("memory: no LLM configured (add with infer: false, or set Config.LLM)")
)

// Invalidf returns an error that matches ErrInvalid.
func Invalidf(format string, args ...any) error {
	return &invalidError{msg: fmt.Sprintf(format, args...)}
}

type invalidError struct{ msg string }

func (e *invalidError) Error() string        { return "memory: " + e.msg }
func (e *invalidError) Is(target error) bool { return target == ErrInvalid }

// errScopeRequired is returned when an operation needs a non-empty scope.
func errScopeRequired(op string) error {
	return Invalidf("%s requires at least one of user_id, agent_id, run_id or namespace", op)
}
