package rag

import (
	"context"
	"errors"
	"maps"
	"sort"
	"sync"

	"github.com/nuulabhq/goforest/ai"
)

// VectorRecord represents a single embedded chunk stored in a VectorStore.
type VectorRecord struct {
	Hit
	Vector []float32
}

// VectorStore persists and searches embedded document chunks.
type VectorStore interface {
	// Upsert replaces all chunks belonging to docID with records.
	Upsert(ctx context.Context, docID string, records []VectorRecord) error
	// Delete removes all chunks belonging to docID.
	Delete(ctx context.Context, docID string) error
	// Search returns up to k highest-scoring chunks matching filter (all keys must match).
	Search(ctx context.Context, queryVector []float32, filter map[string]string, k int) ([]Hit, error)
}

// MemoryStore is a concurrency-safe in-memory VectorStore using cosine similarity.
type MemoryStore struct {
	mu   sync.RWMutex
	docs map[string][]VectorRecord
}

var _ VectorStore = (*MemoryStore)(nil)

// NewMemoryStore creates an empty in-memory VectorStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{docs: map[string][]VectorRecord{}}
}

func (m *MemoryStore) Upsert(_ context.Context, docID string, records []VectorRecord) error {
	if docID == "" {
		return errors.New("rag: document ID is required")
	}
	cloned := make([]VectorRecord, len(records))
	for i, r := range records {
		r.Metadata = maps.Clone(r.Metadata)
		vec := make([]float32, len(r.Vector))
		copy(vec, r.Vector)
		r.Vector = vec
		cloned[i] = r
	}
	m.mu.Lock()
	if m.docs == nil {
		m.docs = map[string][]VectorRecord{}
	}
	m.docs[docID] = cloned
	m.mu.Unlock()
	return nil
}

func (m *MemoryStore) Delete(_ context.Context, docID string) error {
	m.mu.Lock()
	delete(m.docs, docID)
	m.mu.Unlock()
	return nil
}

func (m *MemoryStore) Search(_ context.Context, queryVector []float32, filter map[string]string, k int) ([]Hit, error) {
	if k <= 0 {
		return nil, errors.New("rag: positive result limit required")
	}
	var hits []Hit
	m.mu.RLock()
	for _, doc := range m.docs {
	next:
		for _, r := range doc {
			for key, want := range filter {
				if got, ok := r.Metadata[key]; !ok || got != want {
					continue next
				}
			}
			if len(queryVector) != len(r.Vector) {
				m.mu.RUnlock()
				return nil, errors.New("embedding dimension mismatch")
			}
			h := r.Hit
			h.Metadata = maps.Clone(h.Metadata)
			h.Score = ai.CosineSimilarity(r.Vector, queryVector)
			hits = append(hits, h)
		}
	}
	m.mu.RUnlock()
	sort.Slice(hits, func(a, b int) bool {
		x, y := hits[a], hits[b]
		if x.Score != y.Score {
			return x.Score > y.Score
		}
		if x.ID != y.ID {
			return x.ID < y.ID
		}
		return x.Start < y.Start
	})
	return hits[:min(k, len(hits))], nil
}
