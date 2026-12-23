package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/llm/internal/request"
)

const (
	DefaultTranscriptionModel = "whisper-1"
	DefaultSpeechModel        = "tts-1"
	DefaultSpeechVoice        = "alloy"
	DefaultImageModel         = "gpt-image-1"
)

var (
	_ core.Transcriber       = (*Client)(nil)
	_ core.SpeechSynthesizer = (*Client)(nil)
	_ core.ImageGenerator    = (*Client)(nil)
)

// Transcribe sends audio bytes to POST /audio/transcriptions (OpenAI Whisper /
// gpt-4o-transcribe, and compatible endpoints such as Groq Whisper).
func (c *Client) Transcribe(ctx context.Context, req core.TranscriptionRequest) (*core.TranscriptionResponse, error) {
	if len(req.Audio) == 0 {
		return nil, errors.New("openai: audio bytes are required for transcription")
	}
	model := req.Model
	if model == "" {
		model = DefaultTranscriptionModel
	}
	filename := req.Filename
	if filename == "" {
		filename = "audio.mp3"
	}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(req.Audio); err != nil {
		return nil, err
	}
	if err := mw.WriteField("model", model); err != nil {
		return nil, err
	}
	if req.Language != "" {
		if err := mw.WriteField("language", req.Language); err != nil {
			return nil, err
		}
	}
	if req.Prompt != "" {
		if err := mw.WriteField("prompt", req.Prompt); err != nil {
			return nil, err
		}
	}
	if req.Temperature != nil {
		if err := mw.WriteField("temperature", strconv.FormatFloat(*req.Temperature, 'f', -1, 64)); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}

	bodyBytes := buf.Bytes()
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.mediaURL("/audio/transcriptions"), bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", mw.FormDataContentType())
	c.applyAuthHeader(httpReq)

	resp, err := request.Do(c.httpClient, httpReq, c.decodeMediaError)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var raw struct {
		Text     string                      `json:"text"`
		Language string                      `json:"language"`
		Duration float64                     `json:"duration"`
		Segments []core.TranscriptionSegment `json:"segments"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, fmt.Errorf("openai: decode transcription: %w", err)
	}
	return &core.TranscriptionResponse{
		Text:     raw.Text,
		Language: raw.Language,
		Duration: raw.Duration,
		Segments: raw.Segments,
		Model:    model,
		Provider: "openai",
	}, nil
}

// Synthesize converts text to audio via POST /audio/speech.
func (c *Client) Synthesize(ctx context.Context, req core.SpeechRequest) (*core.SpeechResponse, error) {
	if strings.TrimSpace(req.Text) == "" {
		return nil, errors.New("openai: text is required for speech synthesis")
	}
	model := req.Model
	if model == "" {
		model = DefaultSpeechModel
	}
	voice := req.Voice
	if voice == "" {
		voice = DefaultSpeechVoice
	}
	format := req.Format
	if format == "" {
		format = "mp3"
	}

	payload := map[string]any{
		"model":           model,
		"input":           req.Text,
		"voice":           voice,
		"response_format": format,
	}
	if req.Speed > 0 {
		payload["speed"] = req.Speed
	}
	if req.Instructions != "" {
		payload["instructions"] = req.Instructions
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.mediaURL("/audio/speech"), bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	c.applyAuthHeader(httpReq)

	resp, err := request.Do(c.httpClient, httpReq, c.decodeMediaError)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	audio, err := io.ReadAll(io.LimitReader(resp.Body, 50<<20))
	if err != nil {
		return nil, fmt.Errorf("openai: read speech audio: %w", err)
	}
	mimeType := resp.Header.Get("Content-Type")
	if mimeType == "" {
		mimeType = audioMIME(format)
	}
	return &core.SpeechResponse{
		Audio:    audio,
		MIME:     mimeType,
		Format:   format,
		Model:    model,
		Provider: "openai",
	}, nil
}

// GenerateImage generates images via POST /images/generations.
func (c *Client) GenerateImage(ctx context.Context, req core.ImageRequest) (*core.ImageResponse, error) {
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, errors.New("openai: prompt is required for image generation")
	}
	model := req.Model
	if model == "" {
		model = DefaultImageModel
	}
	payload := map[string]any{
		"model":  model,
		"prompt": req.Prompt,
	}
	if req.N > 0 {
		payload["n"] = req.N
	}
	if req.Size != "" {
		payload["size"] = req.Size
	}
	if req.Quality != "" {
		payload["quality"] = req.Quality
	}
	if req.ResponseFormat != "" {
		payload["response_format"] = req.ResponseFormat
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.mediaURL("/images/generations"), bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	c.applyAuthHeader(httpReq)

	resp, err := request.Do(c.httpClient, httpReq, c.decodeMediaError)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var raw struct {
		Data []struct {
			URL           string `json:"url"`
			B64JSON       string `json:"b64_json"`
			RevisedPrompt string `json:"revised_prompt"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, fmt.Errorf("openai: decode image response: %w", err)
	}
	imgs := make([]core.GeneratedImage, 0, len(raw.Data))
	for _, d := range raw.Data {
		img := core.GeneratedImage{
			URL:           d.URL,
			Data:          d.B64JSON,
			RevisedPrompt: d.RevisedPrompt,
		}
		if img.Data != "" {
			img.MIME = "image/png"
		}
		imgs = append(imgs, img)
	}
	return &core.ImageResponse{
		Images:   imgs,
		Model:    model,
		Provider: "openai",
	}, nil
}

func (c *Client) mediaURL(path string) string {
	u := strings.TrimRight(c.baseURL, "/") + path
	if c.azureVersion != "" {
		u += "?api-version=" + c.azureVersion
	}
	return u
}

func (c *Client) applyAuthHeader(r *http.Request) {
	if c.azureVersion != "" {
		r.Header.Set("api-key", c.apiKey)
	} else if c.apiKey != "" {
		r.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
}

func (c *Client) decodeMediaError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return fmt.Errorf("openai API error (%d): %s", resp.StatusCode, strings.TrimSpace(string(b)))
}

func audioMIME(format string) string {
	switch strings.ToLower(format) {
	case "wav":
		return "audio/wav"
	case "opus":
		return "audio/opus"
	case "aac":
		return "audio/aac"
	case "flac":
		return "audio/flac"
	case "pcm":
		return "audio/pcm"
	default:
		return "audio/mpeg"
	}
}
