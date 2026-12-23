package llm

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/openai"
)

func encodeAWSEventFrame(eventType string, payload []byte) []byte {
	var hdr bytes.Buffer
	writeStrHeader := func(k, v string) {
		hdr.WriteByte(byte(len(k)))
		hdr.WriteString(k)
		hdr.WriteByte(7) // string type
		_ = binary.Write(&hdr, binary.BigEndian, uint16(len(v)))
		hdr.WriteString(v)
	}
	writeStrHeader(":message-type", "event")
	writeStrHeader(":event-type", eventType)

	headers := hdr.Bytes()
	totalLen := uint32(12 + len(headers) + len(payload) + 4)
	var frame bytes.Buffer
	_ = binary.Write(&frame, binary.BigEndian, totalLen)
	_ = binary.Write(&frame, binary.BigEndian, uint32(len(headers)))
	preludeCRC := crc32.ChecksumIEEE(frame.Bytes())
	_ = binary.Write(&frame, binary.BigEndian, preludeCRC)
	frame.Write(headers)
	frame.Write(payload)
	msgCRC := crc32.ChecksumIEEE(frame.Bytes())
	_ = binary.Write(&frame, binary.BigEndian, msgCRC)
	return frame.Bytes()
}

func TestNativeTrueStreaming(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/chat":
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = w.Write([]byte(`{"message":{"thinking":"hmm","content":"Hel"},"done":false}` + "\n"))
			_, _ = w.Write([]byte(`{"message":{"content":"lo!","tool_calls":[{"function":{"name":"calc","arguments":{"x":1}}}]},"done":true,"done_reason":"stop","prompt_eval_count":10,"eval_count":5}` + "\n"))
		case r.URL.Path == "/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: response.reasoning_summary_text.delta\ndata: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"plan\"}\n\n"))
			_, _ = w.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Hi \"}\n\n"))
			_, _ = w.Write([]byte("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"there\"}\n\n"))
			_, _ = w.Write([]byte("event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":1,\"item\":{\"type\":\"function_call\",\"call_id\":\"fc_1\",\"name\":\"lookup\"}}\n\n"))
			_, _ = w.Write([]byte("event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":1,\"delta\":\"{\\\"id\\\":7}\"}\n\n"))
			_, _ = w.Write([]byte("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":12,\"output_tokens\":4,\"total_tokens\":16}}}\n\n"))
		case strings.HasSuffix(r.URL.Path, "/converse-stream"):
			w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
			_, _ = w.Write(encodeAWSEventFrame("contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":"Bed"}}`)))
			_, _ = w.Write(encodeAWSEventFrame("contentBlockDelta", []byte(`{"contentBlockIndex":0,"delta":{"text":"rock!"}}`)))
			_, _ = w.Write(encodeAWSEventFrame("contentBlockStart", []byte(`{"contentBlockIndex":1,"start":{"toolUse":{"toolUseId":"tu_1","name":"search"}}}`)))
			_, _ = w.Write(encodeAWSEventFrame("contentBlockDelta", []byte(`{"contentBlockIndex":1,"delta":{"toolUse":{"input":"{\"q\":\"go\"}"}}}`)))
			_, _ = w.Write(encodeAWSEventFrame("messageStop", []byte(`{"stopReason":"tool_use"}`)))
			_, _ = w.Write(encodeAWSEventFrame("metadata", []byte(`{"usage":{"inputTokens":20,"outputTokens":8,"totalTokens":28}}`)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()

	// 1. Ollama streaming
	ollama := &Native{Provider: "ollama", Model: "llama3.2", BaseURL: srv.URL, HTTP: srv.Client()}
	evCh, err := ollama.StreamWithTools(ctx, core.ModelRequest{Messages: []core.ChatMessage{{Role: core.RoleUser, Content: "hi"}}})
	if err != nil {
		t.Fatalf("ollama stream: %v", err)
	}
	var deltas []string
	var reasoning string
	var final *core.ModelResponse
	for ev := range evCh {
		if ev.Err != nil {
			t.Fatalf("ollama stream err: %v", ev.Err)
		}
		if ev.TextDelta != "" {
			deltas = append(deltas, ev.TextDelta)
		}
		reasoning += ev.ReasoningDelta
		if ev.Response != nil {
			final = ev.Response
		}
	}
	if len(deltas) != 2 || strings.Join(deltas, "") != "Hello!" || reasoning != "hmm" || final == nil || len(final.ToolCalls) != 1 || final.Usage.TotalTokens != 15 {
		t.Fatalf("ollama mismatch: deltas=%v reasoning=%q final=%+v", deltas, reasoning, final)
	}

	// 2. OpenAI Responses streaming
	respClient := &Native{Provider: "responses", Model: "gpt-5", APIKey: "sk-test", BaseURL: srv.URL, HTTP: srv.Client()}
	evCh, err = respClient.StreamWithTools(ctx, core.ModelRequest{Messages: []core.ChatMessage{{Role: core.RoleUser, Content: "hi"}}})
	if err != nil {
		t.Fatalf("responses stream: %v", err)
	}
	deltas, reasoning, final = nil, "", nil
	for ev := range evCh {
		if ev.Err != nil {
			t.Fatalf("responses err: %v", ev.Err)
		}
		if ev.TextDelta != "" {
			deltas = append(deltas, ev.TextDelta)
		}
		reasoning += ev.ReasoningDelta
		if ev.Response != nil {
			final = ev.Response
		}
	}
	if len(deltas) != 2 || strings.Join(deltas, "") != "Hi there" || reasoning != "plan" || final == nil || len(final.ToolCalls) != 1 || final.ToolCalls[0].Name != "lookup" {
		t.Fatalf("responses mismatch: deltas=%v reasoning=%q final=%+v", deltas, reasoning, final)
	}

	// 3. AWS Bedrock ConverseStream
	bedrock := &Native{
		Provider: "bedrock",
		Model:    "anthropic.claude-sonnet",
		BaseURL:  srv.URL,
		HTTP:     srv.Client(),
		AWS: aws.Config{
			Region:      "us-east-1",
			Credentials: credentials.NewStaticCredentialsProvider("AKIA", "SECRET", ""),
		},
	}
	evCh, err = bedrock.StreamWithTools(ctx, core.ModelRequest{Messages: []core.ChatMessage{{Role: core.RoleUser, Content: "hi"}}})
	if err != nil {
		t.Fatalf("bedrock stream: %v", err)
	}
	deltas, final = nil, nil
	for ev := range evCh {
		if ev.Err != nil {
			t.Fatalf("bedrock err: %v", ev.Err)
		}
		if ev.TextDelta != "" {
			deltas = append(deltas, ev.TextDelta)
		}
		if ev.Response != nil {
			final = ev.Response
		}
	}
	if len(deltas) != 2 || strings.Join(deltas, "") != "Bedrock!" || final == nil || final.FinishReason != "tool_use" || len(final.ToolCalls) != 1 || final.Usage.TotalTokens != 28 {
		t.Fatalf("bedrock mismatch: deltas=%v final=%+v", deltas, final)
	}
}

func TestPresetsAndVoyageEmbedder(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/chat/completions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model": "llama-3.3-70b-versatile",
				"choices": []map[string]any{{
					"message":       map[string]any{"role": "assistant", "content": "fast!"},
					"finish_reason": "stop",
				}},
			})
		case "/embeddings":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data":  []map[string]any{{"embedding": []float32{0.1, 0.2, 0.3}}},
				"usage": map[string]any{"total_tokens": 5},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	groq, err := NewPreset("groq", "gsk_test", "", srv.URL, openai.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatalf("NewPreset(groq): %v", err)
	}
	txt, err := groq.Generate(context.Background(), "ping")
	if err != nil || txt != "fast!" {
		t.Fatalf("groq Generate: txt=%q err=%v", txt, err)
	}
	if _, err := NewPreset("nonexistent", "k", "", ""); err == nil {
		t.Fatal("expected error for unknown preset")
	}

	voyage := NewVoyageEmbedder("vk_test", "voyage-3")
	voyage.BaseURL = srv.URL
	voyage.HTTP = srv.Client()
	vec, err := voyage.EmbedQuery(context.Background(), "hello")
	if err != nil || len(vec) != 3 {
		t.Fatalf("voyage EmbedQuery: vec=%v err=%v", vec, err)
	}
}
