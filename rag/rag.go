// Package rag indexes text documents and returns ranked chunks with source offsets.
package rag

import (
	"context"
	"errors"
	"maps"
	"sync"

	"github.com/nuulabhq/goforest/ai"
	"github.com/nuulabhq/goforest/core"
)

type Document struct {
	ID, Text string
	Metadata map[string]string
}

// Hit uses zero-based rune offsets, End exclusive.
type Hit struct {
	Document
	Start, End int
	Score      float64
}

// Index embeds and searches documents backed by a pluggable VectorStore
// (defaulting to an in-memory store when Store is nil).
type Index struct {
	Model   core.Embedder
	Store   VectorStore
	Chunker Chunker

	mu  sync.Mutex
	mem *MemoryStore
}

type Rerank func(context.Context, string, []Hit) ([]Hit, error)

func (i *Index) store() VectorStore {
	if i.Store != nil {
		return i.Store
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.mem == nil {
		i.mem = NewMemoryStore()
	}
	return i.mem
}

func (i *Index) Ingest(ctx context.Context, doc Document, size, overlap int) error {
	if doc.ID == "" || doc.Text == "" || size <= 0 || overlap < 0 || overlap >= size || i.Model == nil {
		return errors.New("invalid document, model or chunk size")
	}
	var hits []Hit
	if i.Chunker != nil {
		hits = i.Chunker(doc, size, overlap)
	} else {
		runes := []rune(doc.Text)
		for start := 0; start < len(runes); start += size - overlap {
			end := min(start+size, len(runes))
			hits = append(hits, Hit{
				Document: Document{ID: doc.ID, Text: string(runes[start:end]), Metadata: maps.Clone(doc.Metadata)},
				Start:    start,
				End:      end,
			})
			if end == len(runes) {
				break
			}
		}
	}
	if len(hits) == 0 {
		return errors.New("chunker produced no chunks")
	}
	texts := make([]string, len(hits))
	for n, h := range hits {
		texts[n] = h.Text
	}
	vectors, err := i.Model.Embed(ctx, texts)
	if err != nil {
		return err
	}
	if len(vectors) != len(hits) {
		return errors.New("embedding count mismatch")
	}
	records := make([]VectorRecord, len(hits))
	for n, v := range vectors {
		if len(v) == 0 || len(v) != len(vectors[0]) {
			return errors.New("invalid embedding")
		}
		records[n] = VectorRecord{Hit: hits[n], Vector: v}
	}
	return i.store().Upsert(ctx, doc.ID, records)
}

// Delete removes all indexed chunks belonging to docID.
func (i *Index) Delete(ctx context.Context, docID string) error {
	return i.store().Delete(ctx, docID)
}

// IngestDocuments ingests a slice of documents (for example from FileLoader.LoadGlob).
func (i *Index) IngestDocuments(ctx context.Context, docs []Document, size, overlap int) error {
	for _, doc := range docs {
		if err := i.Ingest(ctx, doc, size, overlap); err != nil {
			return err
		}
	}
	return nil
}

func (i *Index) Search(ctx context.Context, query string, filter map[string]string, k int, rerank Rerank) ([]Hit, error) {
	if i.Model == nil || k <= 0 {
		return nil, errors.New("model and positive result limit required")
	}
	v, err := i.Model.EmbedQuery(ctx, query)
	if err != nil {
		return nil, err
	}
	fetchK := k
	if rerank != nil {
		fetchK = max(k*3, k+10)
	}
	hits, err := i.store().Search(ctx, v, filter, fetchK)
	if err != nil {
		return nil, err
	}
	if rerank != nil && len(hits) > 0 {
		hits, err = rerank(ctx, query, hits)
		if err != nil {
			return nil, err
		}
	}
	return hits[:min(k, len(hits))], nil
}

// AsContextRetriever adapts Index into an ai.ContextRetriever for drop-in use
// with ToolLoopConfig.DynamicContext.
func (i *Index) AsContextRetriever(filter map[string]string, rerank Rerank) ai.ContextRetriever {
	return ai.ContextRetrieverFunc(func(ctx context.Context, query string, topK int) ([]ai.ContextChunk, error) {
		hits, err := i.Search(ctx, query, filter, topK, rerank)
		if err != nil {
			return nil, err
		}
		chunks := make([]ai.ContextChunk, len(hits))
		for idx, h := range hits {
			chunks[idx] = ai.ContextChunk{Source: h.ID, Text: h.Text, Score: h.Score}
		}
		return chunks, nil
	})
}
