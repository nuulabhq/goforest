package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"

	"github.com/nuulabhq/goforest/core"
)

type embeddingsRequest struct {
	Dimensions     int      `json:"dimensions,omitempty"`
	Model          string   `json:"model"`
	Input          []string `json:"input"`
	EncodingFormat string   `json:"encoding_format,omitempty"`
}

type embeddingsResponse struct {
	Model string `json:"model"`
	Data  []struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
	Usage *openUsage `json:"usage"`
}

// Embed returns one embedding per input text using the configured embedding
// model (DefaultEmbeddingModel unless WithEmbeddingModel is set).
func (c *Client) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	res, err := c.EmbedWithUsage(ctx, core.EmbeddingRequest{Texts: texts})
	if err != nil {
		return nil, err
	}
	return res.Embeddings, nil
}

// EmbedQuery returns the embedding for a single search query.
func (c *Client) EmbedQuery(ctx context.Context, query string) ([]float32, error) {
	res, err := c.EmbedWithUsage(ctx, core.EmbeddingRequest{Texts: []string{query}, Query: true})
	if err != nil {
		return nil, err
	}
	return res.Embeddings[0], nil
}

// EmbedWithUsage calls POST /embeddings (batched by 2048 inputs) and reports
// token usage. OpenAI embeddings do not distinguish queries from documents.
func (c *Client) EmbedWithUsage(ctx context.Context, req core.EmbeddingRequest) (*core.EmbeddingResponse, error) {
	if len(req.Texts) == 0 {
		return nil, fmt.Errorf("openai: no texts to embed")
	}
	out := &core.EmbeddingResponse{
		Embeddings: make([][]float32, 0, len(req.Texts)),
		Model:      c.embeddingModel,
		Provider:   "openai",
	}
	for start := 0; start < len(req.Texts); start += maxEmbeddingBatch {
		end := min(start+maxEmbeddingBatch, len(req.Texts))
		batch := req.Texts[start:end]
		resp, err := c.post(ctx, "/embeddings", embeddingsRequest{
			Model: c.embeddingModel,
			Input: batch, Dimensions: req.Dimensions,
			EncodingFormat: "float",
		})
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var parsed embeddingsResponse
		if err := json.Unmarshal(body, &parsed); err != nil {
			return nil, err
		}
		if len(parsed.Data) != len(batch) {
			return nil, fmt.Errorf("openai: expected %d embeddings, got %d", len(batch), len(parsed.Data))
		}
		sort.Slice(parsed.Data, func(i, j int) bool { return parsed.Data[i].Index < parsed.Data[j].Index })
		for _, d := range parsed.Data {
			out.Embeddings = append(out.Embeddings, d.Embedding)
		}
		if parsed.Model != "" {
			out.Model = parsed.Model
		}
		out.Usage = out.Usage.Add(parsed.Usage.core())
	}
	return out, nil
}
