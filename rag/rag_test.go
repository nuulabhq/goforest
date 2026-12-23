package rag

import (
	"context"
	"testing"
)

type embeddings struct{}

func (embeddings) Embed(_ context.Context, values []string) ([][]float32, error) {
	out := make([][]float32, len(values))
	for i := range values {
		out[i] = []float32{float32(i), 1}
	}
	return out, nil
}
func (embeddings) EmbedQuery(context.Context, string) ([]float32, error) { return []float32{1, 1}, nil }
func TestSearch(t *testing.T) {
	i := Index{Model: embeddings{}}
	if err := i.Ingest(t.Context(), Document{"doc", "héllo", map[string]string{"tag": "blue"}}, 3, 1); err != nil {
		t.Fatal(err)
	}
	hits, err := i.Search(t.Context(), "q", map[string]string{"tag": "blue"}, 1, nil)
	if err != nil || len(hits) != 1 || hits[0].Start != 2 || hits[0].Text != "llo" {
		t.Fatal(hits, err)
	}
	hits, err = i.Search(t.Context(), "q", map[string]string{"tag": "red"}, 1, nil)
	if err != nil || len(hits) != 0 {
		t.Fatal(hits, err)
	}
}
