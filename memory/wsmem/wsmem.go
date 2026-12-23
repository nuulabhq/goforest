// Package wsmem lets workspace memory slots use long-term memory: Provider
// implements workspace.MemoryProvider on top of any memory.Memory, so slot
// recall becomes a relevance search instead of a substring match.
//
//	slot := workspace.MemorySlot{Name: "prefs", Provider: wsmem.New(mem, wsmem.Options{}), Scope: workspace.ByPrincipal}
package wsmem

import (
	"context"
	"fmt"
	"strings"

	"github.com/nuulabhq/goforest/memory"
	"github.com/nuulabhq/goforest/workspace"
)

// Options configures the provider.
type Options struct {
	// ScopeFor maps a slot and a workspace scope key (e.g. "principal:alice"
	// or "global") to a memory scope. Default: UserID = the scope key without
	// its "principal:" prefix, Namespace = "workspace:" + slot.
	ScopeFor func(slot, scopeKey string) memory.Scope
	// Limit caps recalled entries. Default 20.
	Limit int
}

// Provider implements workspace.MemoryProvider.
type Provider struct {
	m    memory.Memory
	opts Options
}

var _ workspace.MemoryProvider = (*Provider)(nil)

// New returns a provider backed by m.
func New(m memory.Memory, opts Options) *Provider {
	if opts.ScopeFor == nil {
		opts.ScopeFor = DefaultScope
	}
	if opts.Limit <= 0 {
		opts.Limit = 20
	}
	return &Provider{m: m, opts: opts}
}

// DefaultScope is the default Options.ScopeFor.
func DefaultScope(slot, scopeKey string) memory.Scope {
	user := strings.TrimPrefix(scopeKey, "principal:")
	if user == "" {
		user = "anonymous"
	}
	return memory.Scope{UserID: user, Namespace: "workspace:" + slot}
}

func entryOf(it memory.Item) workspace.MemoryEntry {
	key, _ := it.Metadata["key"].(string)
	if key == "" {
		key = it.ID
	}
	return workspace.MemoryEntry{Key: key, Value: it.Text, UpdatedAt: it.UpdatedAt}
}

// Recall returns the entries most relevant to query (all entries, newest
// first, when the query is empty or matches nothing).
func (p *Provider) Recall(ctx context.Context, slot, scopeKey, query string) ([]workspace.MemoryEntry, error) {
	scope := p.opts.ScopeFor(slot, scopeKey)
	if strings.TrimSpace(query) != "" {
		hits, err := p.m.Search(ctx, memory.SearchRequest{Query: query, Scope: scope, Limit: p.opts.Limit})
		if err != nil {
			return nil, err
		}
		if len(hits) > 0 {
			out := make([]workspace.MemoryEntry, len(hits))
			for i, h := range hits {
				out[i] = entryOf(h.Item)
			}
			return out, nil
		}
	}
	items, err := p.m.List(ctx, memory.ListRequest{Scope: scope, Limit: p.opts.Limit})
	if err != nil {
		return nil, err
	}
	out := make([]workspace.MemoryEntry, len(items))
	for i, it := range items {
		out[i] = entryOf(it)
	}
	return out, nil
}

func (p *Provider) find(ctx context.Context, scope memory.Scope, key string) (*memory.Item, error) {
	items, err := p.m.List(ctx, memory.ListRequest{Scope: scope, Filters: map[string]any{"key": key}, Limit: 1})
	if err != nil || len(items) == 0 {
		return nil, err
	}
	return &items[0], nil
}

// Save stores value under key (replacing the previous value, which stays in
// the memory's history).
func (p *Provider) Save(ctx context.Context, slot, scopeKey, key, value string) error {
	if strings.TrimSpace(key) == "" || strings.TrimSpace(value) == "" {
		return fmt.Errorf("wsmem: key and value are required")
	}
	scope := p.opts.ScopeFor(slot, scopeKey)
	existing, err := p.find(ctx, scope, key)
	if err != nil {
		return err
	}
	if existing != nil {
		if existing.Text == value {
			return nil
		}
		_, err := p.m.Update(ctx, existing.ID, value, nil)
		return err
	}
	_, err = p.m.Add(ctx, memory.AddRequest{
		Text:     value,
		Scope:    scope,
		Metadata: map[string]any{"key": key, "slot": slot},
		Infer:    memory.Bool(false),
	})
	return err
}

// Remove deletes the entry stored under key, if any.
func (p *Provider) Remove(ctx context.Context, slot, scopeKey, key string) error {
	existing, err := p.find(ctx, p.opts.ScopeFor(slot, scopeKey), key)
	if err != nil || existing == nil {
		return err
	}
	return p.m.Delete(ctx, existing.ID)
}
