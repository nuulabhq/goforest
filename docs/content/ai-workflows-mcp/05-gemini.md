# Gemini chat and embeddings

Index policy documents and search them with Gemini embeddings, then use the matching passage in a chat response.

## Index the help center and search it from chat

Use one client with separate model IDs for text and embeddings. On publication, embed the changed policy paragraphs and save each vector with its article ID and revision. At request time, embed just the question. Your vector index returns the closest authorized passage, which becomes the evidence for a chat response.

```go
package example

import (
	"context"
	"errors"
	"time"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/gemini"
)

type HelpCenter struct{ Client *gemini.Client }

func NewHelpCenter(chat, embedding string) HelpCenter {
	return HelpCenter{gemini.New("", gemini.WithModel(chat),
		gemini.WithEmbeddingModel(embedding), gemini.WithTimeout(30*time.Second))}
}

func (h HelpCenter) Index(ctx context.Context, paragraphs []string) ([][]float32, error) {
	vectors, err := h.Client.Embed(ctx, paragraphs)
	if err != nil {
		return nil, err
	}
	if len(vectors) != len(paragraphs) {
		return nil, errors.New("incomplete embedding batch")
	}
	return vectors, nil
}

func (h HelpCenter) Answer(ctx context.Context, question string, nearest func(context.Context, []float32) (string, error)) (string, error) {
	query, err := h.Client.EmbedQuery(ctx, question)
	if err != nil {
		return "", err
	}
	passage, err := nearest(ctx, query)
	if err != nil {
		return "", err
	}
	if passage == "" {
		return "", errors.New("no matching policy")
	}
	return h.Client.GenerateChat(ctx, []core.Message{
		{Role: core.RoleSystem, Content: "Use the policy excerpt. If it does not answer the question, say so."},
		{Role: core.RoleUser, Content: "Policy: " + passage + "\nQuestion: " + question},
	}, core.WithMaxTokens(180))
}
```

Passing an empty credential uses the environment lookup described below. `Index` returns one vector per paragraph. Keep the document vectors and later question vectors on the same embedding model and width. If the store limits vector width, specify the supported dimension on **both** requests with [EmbedWithUsage](/reference/llm/gemini#Client.EmbedWithUsage).

```go
batch, err := help.Client.EmbedWithUsage(ctx, core.EmbeddingRequest{
    Texts: paragraphs, Dimensions: width,
})
if err != nil { return err }
questionVector, err := help.Client.EmbedWithUsage(ctx, core.EmbeddingRequest{
    Texts: []string{question}, Dimensions: width, Query: true,
})
```

With a return policy of 30 days, the answer should retain that figure. If the wrong policy appears, inspect the selected article before changing the prompt. [Forest retrieval](/docs/ai-workflows-mcp/retrieval) can handle chunking and indexing when you want those operations in the same application.

## Choose chat and search models independently

A help center indexes a return policy once and searches it for every customer question. It also asks a language model to explain the selected paragraph. These operations use two model identifiers even when they share one [gemini.Client](/reference/llm/gemini#Client).

[gemini.New](/reference/llm/gemini#New) starts with `gemini-3-flash-preview` for chat and `gemini-embedding-001` for vectors. Override them with `WithModel` and `WithEmbeddingModel`. An empty key selects `GEMINI_API_KEY`, then `GOOGLE_API_KEY`. The default HTTP timeout is five minutes. Set a shorter operation deadline using the incoming request context when a search must complete quickly.

The default prefix is `https://generativelanguage.googleapis.com/v1beta`. Forest builds URLs under `/models/{model}` and sends the key in `x-goog-api-key`. [WithVertex](/reference/llm/gemini#WithVertex) changes the prefix and uses a bearer token. Supply the publisher URL and the token explicitly. The option only changes request construction and leaves token refresh to your application.

## Verify document and query vectors

The text count determines the HTTP operation. The purpose of the vector determines `taskType`. A one-paragraph document and a one-question search both use `embedContent`, but carry different task types.

Save this as `gemini_test.go`. Run `go test -v /path/to/gemini_test.go` from the Forest checkout. The two-dimensional vectors make ordering visible. They are synthetic coordinates for a transport test.

```go
package example_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/gemini"
)

type searchTransport struct{ calls int }

func (s *searchTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	s.calls++
	type item struct {
		Task string `json:"taskType"`
		Size int    `json:"outputDimensionality"`
	}
	var payload struct {
		item
		Requests []item `json:"requests"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		return nil, err
	}
	var body string
	switch {
	case strings.HasSuffix(r.URL.Path, ":batchEmbedContents"):
		if len(payload.Requests) != 2 {
			return nil, fmt.Errorf("unexpected batch size %d", len(payload.Requests))
		}
		for _, req := range payload.Requests {
			if req.Task != "RETRIEVAL_DOCUMENT" || req.Size != 2 {
				return nil, fmt.Errorf("document settings %#v", req)
			}
		}
		body = `{"embeddings":[{"values":[1,0]},{"values":[0,1]}]}`
	case strings.HasSuffix(r.URL.Path, ":embedContent"):
		if payload.Task != "RETRIEVAL_QUERY" || payload.Size != 2 {
			return nil, fmt.Errorf("query settings %#v", payload.item)
		}
		body = `{"embedding":{"values":[0,1]}}`
	default:
		return nil, fmt.Errorf("unexpected route %s", r.URL.Path)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestSearchVectors(t *testing.T) {
	transport := &searchTransport{}
	client := gemini.New("fixture", gemini.WithHTTPClient(&http.Client{Transport: transport}))
	docs, err := client.EmbedWithUsage(t.Context(), core.EmbeddingRequest{
		Texts: []string{"Delivery is free.", "Returns close after 30 days."}, Dimensions: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	query, err := client.EmbedWithUsage(t.Context(), core.EmbeddingRequest{
		Texts: []string{"When can I return an order?"}, Query: true, Dimensions: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if transport.calls != 2 || len(docs.Embeddings) != 2 ||
		docs.Embeddings[1][1] != 1 || query.Embeddings[0][1] != 1 {
		t.Fatal("document order or query vector changed")
	}
}
```

Expect two calls. The second document and the query share the second coordinate. To exercise the count check, remove one vector from the batch reply. The client reports that it expected two embeddings.

## Scale the index

[EmbedWithUsage](/reference/llm/gemini#Client.EmbedWithUsage) rejects an empty list. It batches multiple texts in groups of up to 100. A list of 101 therefore makes two batch calls. The result preserves batch order. The current embedding adapter does not populate token usage, so track external costs independently.

Store the embedding model and actual vector length with each index version. When you change either, build a replacement index, issue known queries against it, then switch reads. A matching dimension alone cannot establish compatibility between two models. See [SequoiaRAG](/examples/17_doc_intelligence) for a local document pipeline.

## Carry state across chat turns

The chat adapter uses `generateContent` for a complete result and `streamGenerateContent` with server-sent events for streaming. It collects system instructions separately and converts assistant turns to the model role. In the returned usage, output tokens include both candidate and thought tokens. `ReasoningTokens` exposes the thought count separately. Adding that count to output again inflates the total.

When a response asks for a function, keep the original `core.ToolCall`. Forest stores the provider's opaque thought signature on `Signature`. Rebuilding the call from just its name and argument map drops that field. An absent provider ID receives a local `gemini_call_` identifier for matching results. Forest omits its synthetic ID on the outbound request. Keep related tool results together so Forest can send them in one content group.

## Diagnose schema differences

[SanitizeSchema](/reference/llm/gemini#SanitizeSchema) adapts both tool and output schemas. It inlines supported local references, maps nullable unions, rewrites `const` as an enum and removes undeclared required properties. A closed object's `additionalProperties` constraint can disappear during conversion. Validate the decoded object against application rules before acting on it.

Check schema adaptation, request signatures and streaming with local tests.

```bash
go test ./llm/gemini -run 'Test(SanitizeSchema|GenerateWithTools_SchemaSignaturesAndGroupedResponses|StreamChat_IsIncrementalSSE|Embeddings)$' -v
```

Continue to [structured output](/docs/ai-workflows-mcp/structured-output) for typed validation or [routing](/docs/ai-workflows-mcp/routing) for provider selection.
