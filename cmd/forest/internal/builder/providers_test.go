package builder

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/anthropic"
	"github.com/nuulabhq/goforest/llm/gemini"
	"github.com/nuulabhq/goforest/llm/openai"
)

// Exercise the real adapters against local protocol fixtures, with no model
// charges, network secrets, or dependency on live model availability.
func TestPlannerProviderContracts(t *testing.T) {
	const plan = `{"models":{"Shelf":{"fields":{"label":"string"}},"Copy":{"fields":{"isbn":"string"},"relations":{"shelf":"Shelf"}}}}`
	for name, tc := range map[string]struct {
		response string
		client   func(url string) core.LLM
	}{
		"openai":    {`{"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, func(url string) core.LLM { return openai.New("example", openai.WithBaseURL(url)) }},
		"anthropic": {`{"model":"fixture","stop_reason":"end_turn","content":[{"type":"text","text":%q}],"usage":{}}`, func(url string) core.LLM { return anthropic.New("example", anthropic.WithBaseURL(url)) }},
		"gemini":    {`{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":%q}]}}]}`, func(url string) core.LLM { return gemini.New("example", gemini.WithBaseURL(url)) }},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				data, err := io.ReadAll(r.Body)
				if err != nil || !strings.Contains(string(data), "library copies") {
					t.Error("task not delivered")
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, tc.response, plan)
			}))
			defer srv.Close()
			d, err := Plan(t.Context(), Request{Task: "Track library copies", Model: tc.client(srv.URL)})
			if err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 || len(d.Models) != 2 || d.Models["Copy"].Fields["shelf_id"].Type != "bigint" || len(d.Models["Shelf"].Policy.Read) != 0 {
				t.Fatal(calls.Load(), d)
			}
		})
	}
}
