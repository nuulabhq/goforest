package ai

import (
	"context"
	"fmt"
	"math"

	"github.com/nuulabhq/goforest/core"
)

// EmbedRequest configures a single embedding call (AI SDK embed equivalent).
type EmbedRequest struct {
	Dimensions int
	Model      core.Embedder
	Value      string
}

// EmbedResult holds a single embedding vector.
type EmbedResult struct {
	Value     string     `json:"value"`
	Embedding []float32  `json:"embedding"`
	Usage     core.Usage `json:"usage"`
	Model     string     `json:"model,omitempty"`
	Provider  string     `json:"provider,omitempty"`
}

// EmbedManyRequest configures a batch embedding call (AI SDK embedMany equivalent).
type EmbedManyRequest struct {
	Dimensions int
	Model      core.Embedder
	Values     []string
}

// EmbedManyResult holds batch embedding vectors.
type EmbedManyResult struct {
	Values     []string    `json:"values"`
	Embeddings [][]float32 `json:"embeddings"`
	Usage      core.Usage  `json:"usage"`
	Model      string      `json:"model,omitempty"`
	Provider   string      `json:"provider,omitempty"`
}

// Embed generates a query-optimized embedding vector for a single text value.
func Embed(ctx context.Context, req EmbedRequest) (out *EmbedResult, err error) {
	if req.Model == nil {
		return nil, fmt.Errorf("ai: embedder model is required")
	}
	ctx, span := startEmbedSpan(ctx, req.Model, 1, true)
	defer func() {
		if out != nil {
			endEmbedSpan(span, out.Usage, out.Model, out.Provider, nil)
			return
		}
		endEmbedSpan(span, core.Usage{}, "", "", err)
	}()
	if ue, ok := req.Model.(core.UsageEmbedder); ok {
		res, err := ue.EmbedWithUsage(ctx, core.EmbeddingRequest{Dimensions: req.Dimensions, Texts: []string{req.Value}, Query: true})
		if err != nil {
			return nil, err
		}
		if len(res.Embeddings) != 1 {
			return nil, fmt.Errorf("ai: expected 1 embedding, got %d", len(res.Embeddings))
		}
		return &EmbedResult{Value: req.Value, Embedding: res.Embeddings[0], Usage: res.Usage, Model: res.Model, Provider: res.Provider}, nil
	}
	vec, err := req.Model.EmbedQuery(ctx, req.Value)
	if err != nil {
		return nil, err
	}
	return &EmbedResult{Value: req.Value, Embedding: vec}, nil
}

// EmbedMany generates embedding vectors for multiple documents/values.
func EmbedMany(ctx context.Context, req EmbedManyRequest) (out *EmbedManyResult, err error) {
	if req.Model == nil {
		return nil, fmt.Errorf("ai: embedder model is required")
	}
	ctx, span := startEmbedSpan(ctx, req.Model, len(req.Values), false)
	defer func() {
		if out != nil {
			endEmbedSpan(span, out.Usage, out.Model, out.Provider, nil)
			return
		}
		endEmbedSpan(span, core.Usage{}, "", "", err)
	}()
	if ue, ok := req.Model.(core.UsageEmbedder); ok {
		res, err := ue.EmbedWithUsage(ctx, core.EmbeddingRequest{Dimensions: req.Dimensions, Texts: req.Values})
		if err != nil {
			return nil, err
		}
		return &EmbedManyResult{Values: req.Values, Embeddings: res.Embeddings, Usage: res.Usage, Model: res.Model, Provider: res.Provider}, nil
	}
	vecs, err := req.Model.Embed(ctx, req.Values)
	if err != nil {
		return nil, err
	}
	return &EmbedManyResult{Values: req.Values, Embeddings: vecs}, nil
}

// CosineSimilarity computes cosine similarity in [-1, 1] between two embedding vectors.
func CosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		va, vb := float64(a[i]), float64(b[i])
		dot += va * vb
		normA += va * va
		normB += vb * vb
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}
