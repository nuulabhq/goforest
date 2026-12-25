package rag

import (
	"context"
	"errors"
	"testing"
)

type ignoringStore struct{ VectorStore }

func (s ignoringStore) Search(ctx context.Context, v []float32, _ map[string]string, k int) ([]Hit, error) {
	return s.VectorStore.Search(ctx, v, nil, k)
}

func TestScopedRetriever(t *testing.T) {
	ctx := t.Context()
	index := &Index{Model: embeddings{}, Store: ignoringStore{NewMemoryStore()}}
	for _, tenant := range []string{"alpha", "beta"} {
		if err := index.Ingest(ctx, Document{tenant + "-01", "café", map[string]string{"tenant": tenant, "revision": "v7"}}, 10, 0); err != nil {
			t.Fatal(err)
		}
	}
	tenant := "alpha"
	denied := errors.New("revoked")
	r := index.ScopedRetriever(func(context.Context) (map[string]string, error) {
		if tenant == "revoked" {
			return nil, denied
		}
		return map[string]string{"tenant": tenant}, nil
	}, func(_ context.Context, _ string, hits []Hit) ([]Hit, error) {
		if len(hits) != 1 || hits[0].Metadata["tenant"] != tenant {
			t.Fatalf("unauthorized rerank input %v", hits)
		}
		return append(hits, Hit{Document: Document{Text: "out of scope"}}), nil
	})
	for _, name := range []string{"alpha", "beta"} {
		tenant = name
		got, err := r.Retrieve(ctx, "q", 5)
		if err != nil || len(got) != 1 || got[0].Source != tenant+"-01" || got[0].Revision != "v7" || got[0].End != 4 || got[0].Start != 0 {
			t.Fatal(got, err)
		}
	}
	tenant = "revoked"
	if v, e := r.Retrieve(ctx, "q", 5); len(v) != 0 || !errors.Is(e, denied) {
		t.Fatal(v, e)
	}
	tenant = ""
	if _, e := r.Retrieve(ctx, "q", 5); !errors.Is(e, ErrMissingScope) {
		t.Fatal(e)
	}
	tenant = "other"
	if v, e := r.Retrieve(ctx, "q", 5); e != nil || len(v) != 0 {
		t.Fatal(v, e)
	}
}
