package rag

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// CohereReranker returns a rag.Rerank backed by Cohere's /v2/rerank API.
// Leave baseURL empty for "https://api.cohere.com/v2", model empty for "rerank-v3.5".
func CohereReranker(apiKey, model, baseURL string, client *http.Client) Rerank {
	if model == "" {
		model = "rerank-v3.5"
	}
	if baseURL == "" {
		baseURL = "https://api.cohere.com/v2"
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/rerank"
	return func(ctx context.Context, query string, hits []Hit) ([]Hit, error) {
		if len(hits) == 0 {
			return hits, nil
		}
		docs := make([]string, len(hits))
		for i, h := range hits {
			docs[i] = h.Text
		}
		raw, err := json.Marshal(map[string]any{
			"model":     model,
			"query":     query,
			"documents": docs,
		})
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
			return nil, fmt.Errorf("cohere rerank HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
		}
		var out struct {
			Results []struct {
				Index          int     `json:"index"`
				RelevanceScore float64 `json:"relevance_score"`
			} `json:"results"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			return nil, err
		}
		return reorderHits(hits, out.Results)
	}
}

// VoyageReranker returns a rag.Rerank backed by Voyage AI's /v1/rerank API.
// Leave baseURL empty for "https://api.voyageai.com/v1", model empty for "rerank-2".
func VoyageReranker(apiKey, model, baseURL string, client *http.Client) Rerank {
	if model == "" {
		model = "rerank-2"
	}
	if baseURL == "" {
		baseURL = "https://api.voyageai.com/v1"
	}
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/rerank"
	return func(ctx context.Context, query string, hits []Hit) ([]Hit, error) {
		if len(hits) == 0 {
			return hits, nil
		}
		docs := make([]string, len(hits))
		for i, h := range hits {
			docs[i] = h.Text
		}
		raw, err := json.Marshal(map[string]any{
			"model":     model,
			"query":     query,
			"documents": docs,
		})
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
			return nil, fmt.Errorf("voyage rerank HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
		}
		var out struct {
			Data []struct {
				Index          int     `json:"index"`
				RelevanceScore float64 `json:"relevance_score"`
			} `json:"data"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			return nil, err
		}
		return reorderHits(hits, out.Data)
	}
}

func reorderHits(hits []Hit, scores []struct {
	Index          int     `json:"index"`
	RelevanceScore float64 `json:"relevance_score"`
}) ([]Hit, error) {
	if len(scores) == 0 {
		return nil, errors.New("reranker returned no results")
	}
	ranked := make([]Hit, 0, len(scores))
	for _, s := range scores {
		if s.Index < 0 || s.Index >= len(hits) {
			continue
		}
		h := hits[s.Index]
		h.Score = s.RelevanceScore
		ranked = append(ranked, h)
	}
	sort.Slice(ranked, func(i, j int) bool { return ranked[i].Score > ranked[j].Score })
	return ranked, nil
}

// ReciprocalRankFusion merges multiple ranked Hit lists (e.g. vector + lexical
// search) using RRF with smoothing constant k (default 60 when k <= 0).
func ReciprocalRankFusion(k int, lists ...[]Hit) []Hit {
	if k <= 0 {
		k = 60
	}
	type key struct {
		id    string
		start int
		end   int
	}
	scores := map[key]float64{}
	byKey := map[key]Hit{}
	for _, list := range lists {
		for rank, h := range list {
			id := key{id: h.ID, start: h.Start, end: h.End}
			scores[id] += 1.0 / float64(k+rank+1)
			if _, ok := byKey[id]; !ok {
				byKey[id] = h
			}
		}
	}
	out := make([]Hit, 0, len(byKey))
	for id, h := range byKey {
		h.Score = scores[id]
		out = append(out, h)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].Start < out[j].Start
	})
	return out
}
