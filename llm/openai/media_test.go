package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nuulabhq/goforest/core"
)

func TestOpenAIMediaTranscribeSpeechImage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/audio/transcriptions":
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data;") {
				http.Error(w, "expected multipart", http.StatusBadRequest)
				return
			}
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if r.FormValue("model") != "whisper-1" || r.FormValue("language") != "en" {
				http.Error(w, "unexpected fields", http.StatusBadRequest)
				return
			}
			f, hdr, err := r.FormFile("file")
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			defer f.Close()
			data, _ := io.ReadAll(f)
			if hdr.Filename != "clip.wav" || string(data) != "RIFFDATA" {
				http.Error(w, "bad audio", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"text":     "hello world",
				"language": "en",
				"duration": 1.25,
			})
		case "/audio/speech":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if body["input"] != "say hi" || body["voice"] != "nova" || body["response_format"] != "wav" {
				http.Error(w, "bad speech request", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write([]byte("WAVBYTES"))
		case "/images/generations":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if body["prompt"] != "a gopher" || body["size"] != "1024x1024" {
				http.Error(w, "bad image request", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"b64_json": "iVBORw0KGgo=", "revised_prompt": "a blue gopher"},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := New("test-key", WithBaseURL(srv.URL), WithHTTPClient(srv.Client()))
	ctx := context.Background()

	// Transcribe
	temp := 0.0
	tr, err := client.Transcribe(ctx, core.TranscriptionRequest{
		Audio:       []byte("RIFFDATA"),
		Filename:    "clip.wav",
		Language:    "en",
		Temperature: &temp,
	})
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	if tr.Text != "hello world" || tr.Language != "en" || tr.Duration != 1.25 {
		t.Fatalf("unexpected transcript: %+v", tr)
	}

	// Speech synthesis
	sp, err := client.Synthesize(ctx, core.SpeechRequest{
		Text:   "say hi",
		Voice:  "nova",
		Format: "wav",
		Speed:  1.1,
	})
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if string(sp.Audio) != "WAVBYTES" || sp.MIME != "audio/wav" {
		t.Fatalf("unexpected speech: %+v", sp)
	}

	// Image generation
	img, err := client.GenerateImage(ctx, core.ImageRequest{
		Prompt: "a gopher",
		Size:   "1024x1024",
		N:      1,
	})
	if err != nil {
		t.Fatalf("GenerateImage: %v", err)
	}
	if len(img.Images) != 1 || img.Images[0].Data != "iVBORw0KGgo=" || img.Images[0].RevisedPrompt != "a blue gopher" {
		t.Fatalf("unexpected image response: %+v", img)
	}
}
