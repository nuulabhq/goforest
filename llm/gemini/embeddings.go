package gemini

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/nuulabhq/goforest/core"
)

// maxEmbeddingBatch is the maximum number of requests per batchEmbedContents call.
const maxEmbeddingBatch = 100

type embedContentRequest struct {
	Dimensions int           `json:"outputDimensionality,omitempty"`
	Model      string        `json:"model"`
	Content    systemContent `json:"content"`
	TaskType   string        `json:"taskType,omitempty"`
}

type embedValues struct {
	Values []float32 `json:"values"`
}

// Embed returns document embeddings (taskType RETRIEVAL_DOCUMENT) for texts
// using the configured embedding model (DefaultEmbeddingModel by default).
func (c *Client) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	res, err := c.EmbedWithUsage(ctx, core.EmbeddingRequest{Texts: texts})
	if err != nil {
		return nil, err
	}
	return res.Embeddings, nil
}

// EmbedQuery returns a query embedding (taskType RETRIEVAL_QUERY).
func (c *Client) EmbedQuery(ctx context.Context, query string) ([]float32, error) {
	res, err := c.EmbedWithUsage(ctx, core.EmbeddingRequest{Texts: []string{query}, Query: true})
	if err != nil {
		return nil, err
	}
	return res.Embeddings[0], nil
}

// EmbedWithUsage embeds texts with embedContent (single input) or
// batchEmbedContents (batched by 100). The Gemini embeddings API does not
// report token usage, so Usage is zero.
func (c *Client) EmbedWithUsage(ctx context.Context, req core.EmbeddingRequest) (*core.EmbeddingResponse, error) {
	if len(req.Texts) == 0 {
		return nil, fmt.Errorf("gemini: no texts to embed")
	}
	model := strings.TrimPrefix(c.embeddingModel, "models/")
	task := "RETRIEVAL_DOCUMENT"
	if req.Query {
		task = "RETRIEVAL_QUERY"
	}
	newReq := func(text string) embedContentRequest {
		return embedContentRequest{
			Model: "models/" + model, Dimensions: req.Dimensions,
			Content:  systemContent{Parts: []textPart{{Text: text}}},
			TaskType: task,
		}
	}
	out := &core.EmbeddingResponse{Model: model, Provider: "gemini", Embeddings: make([][]float32, 0, len(req.Texts))}

	if len(req.Texts) == 1 {
		resp, err := c.do(ctx, c.modelURL(model, "embedContent"), newReq(req.Texts[0]))
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
		var parsed struct {
			Embedding embedValues `json:"embedding"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return nil, err
		}
		if len(parsed.Embedding.Values) == 0 {
			return nil, fmt.Errorf("gemini: empty embedding returned")
		}
		out.Embeddings = append(out.Embeddings, parsed.Embedding.Values)
		return out, nil
	}

	for start := 0; start < len(req.Texts); start += maxEmbeddingBatch {
		end := min(start+maxEmbeddingBatch, len(req.Texts))
		reqs := make([]embedContentRequest, 0, end-start)
		for _, t := range req.Texts[start:end] {
			reqs = append(reqs, newReq(t))
		}
		resp, err := c.do(ctx, c.modelURL(model, "batchEmbedContents"), map[string]any{"requests": reqs})
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		var parsed struct {
			Embeddings []embedValues `json:"embeddings"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return nil, err
		}
		if len(parsed.Embeddings) != end-start {
			return nil, fmt.Errorf("gemini: expected %d embeddings, got %d", end-start, len(parsed.Embeddings))
		}
		for _, e := range parsed.Embeddings {
			out.Embeddings = append(out.Embeddings, e.Values)
		}
	}
	return out, nil
}
