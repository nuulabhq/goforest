package rag

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// QdrantConfig configures a Qdrant HTTP VectorStore.
type QdrantConfig struct {
	BaseURL    string // e.g. "http://localhost:6333"
	Collection string // e.g. "forest_docs"
	APIKey     string // optional api-key header for Qdrant Cloud
	HTTPClient *http.Client
}

// QdrantStore implements VectorStore over Qdrant's REST API with zero external dependencies.
type QdrantStore struct {
	baseURL    string
	collection string
	apiKey     string
	client     *http.Client
}

var _ VectorStore = (*QdrantStore)(nil)

// NewQdrantStore creates a QdrantStore targeting cfg.BaseURL and cfg.Collection.
func NewQdrantStore(cfg QdrantConfig) (*QdrantStore, error) {
	if strings.TrimSpace(cfg.BaseURL) == "" || strings.TrimSpace(cfg.Collection) == "" {
		return nil, errors.New("rag: qdrant BaseURL and Collection are required")
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	return &QdrantStore{
		baseURL:    strings.TrimRight(cfg.BaseURL, "/"),
		collection: cfg.Collection,
		apiKey:     cfg.APIKey,
		client:     client,
	}, nil
}

// EnsureCollection creates the collection with Cosine distance if it does not exist.
func (q *QdrantStore) EnsureCollection(ctx context.Context, dims int) error {
	if dims <= 0 {
		return errors.New("rag: positive vector dimensions required")
	}
	payload := map[string]any{
		"vectors": map[string]any{
			"size":     dims,
			"distance": "Cosine",
		},
	}
	return q.doJSON(ctx, http.MethodPut, "/collections/"+url.PathEscape(q.collection), payload, nil)
}

func (q *QdrantStore) Upsert(ctx context.Context, docID string, records []VectorRecord) error {
	if docID == "" {
		return errors.New("rag: document ID is required")
	}
	if err := q.Delete(ctx, docID); err != nil {
		return err
	}
	if len(records) == 0 {
		return nil
	}
	points := make([]map[string]any, 0, len(records))
	for i, r := range records {
		payload := map[string]any{
			"doc_id": docID,
			"text":   r.Text,
			"start":  r.Start,
			"end":    r.End,
		}
		for k, v := range r.Metadata {
			payload["meta_"+k] = v
		}
		points = append(points, map[string]any{
			"id":      qdrantPointUUID(docID, i),
			"vector":  r.Vector,
			"payload": payload,
		})
	}
	return q.doJSON(ctx, http.MethodPut, "/collections/"+url.PathEscape(q.collection)+"/points?wait=true", map[string]any{"points": points}, nil)
}

func (q *QdrantStore) Delete(ctx context.Context, docID string) error {
	body := map[string]any{
		"filter": map[string]any{
			"must": []map[string]any{
				{"key": "doc_id", "match": map[string]any{"value": docID}},
			},
		},
	}
	return q.doJSON(ctx, http.MethodPost, "/collections/"+url.PathEscape(q.collection)+"/points/delete?wait=true", body, nil)
}

func (q *QdrantStore) Search(ctx context.Context, queryVector []float32, filter map[string]string, k int) ([]Hit, error) {
	if len(queryVector) == 0 || k <= 0 {
		return nil, errors.New("rag: query vector and positive limit required")
	}
	body := map[string]any{
		"vector":       queryVector,
		"limit":        k,
		"with_payload": true,
	}
	if len(filter) > 0 {
		must := make([]map[string]any, 0, len(filter))
		for key, val := range filter {
			must = append(must, map[string]any{
				"key":   "meta_" + key,
				"match": map[string]any{"value": val},
			})
		}
		body["filter"] = map[string]any{"must": must}
	}
	var resp struct {
		Result []struct {
			Score   float64        `json:"score"`
			Payload map[string]any `json:"payload"`
		} `json:"result"`
	}
	if err := q.doJSON(ctx, http.MethodPost, "/collections/"+url.PathEscape(q.collection)+"/points/search", body, &resp); err != nil {
		return nil, err
	}
	hits := make([]Hit, 0, len(resp.Result))
	for _, item := range resp.Result {
		h := Hit{Score: item.Score}
		meta := map[string]string{}
		for key, val := range item.Payload {
			switch key {
			case "doc_id":
				h.ID, _ = val.(string)
			case "text":
				h.Text, _ = val.(string)
			case "start":
				if f, ok := val.(float64); ok {
					h.Start = int(f)
				}
			case "end":
				if f, ok := val.(float64); ok {
					h.End = int(f)
				}
			default:
				if strings.HasPrefix(key, "meta_") {
					if s, ok := val.(string); ok {
						meta[strings.TrimPrefix(key, "meta_")] = s
					}
				}
			}
		}
		if len(meta) > 0 {
			h.Metadata = meta
		}
		hits = append(hits, h)
	}
	return hits, nil
}

func (q *QdrantStore) doJSON(ctx context.Context, method, path string, body any, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, q.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if q.apiKey != "" {
		req.Header.Set("api-key", q.apiKey)
	}
	resp, err := q.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return fmt.Errorf("qdrant HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// qdrantPointUUID hashes (docID, idx) into a deterministic UUID string accepted by Qdrant.
func qdrantPointUUID(docID string, idx int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", docID, idx)))
	h := hex.EncodeToString(sum[:16])
	return fmt.Sprintf("%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
}
