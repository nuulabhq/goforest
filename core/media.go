package core

import "context"

// TranscriptionRequest configures a speech-to-text transcription call.
type TranscriptionRequest struct {
	// Audio holds the raw audio bytes to transcribe.
	Audio []byte `json:"-"`
	// Filename hints the audio format (e.g. "audio.mp3", "clip.wav").
	Filename string `json:"filename,omitempty"`
	// Model overrides the provider's default transcription model (e.g. "whisper-1", "gpt-4o-transcribe").
	Model string `json:"model,omitempty"`
	// Language optionally hints the ISO-639-1 language code (e.g. "en").
	Language string `json:"language,omitempty"`
	// Prompt optionally guides terminology or spelling.
	Prompt string `json:"prompt,omitempty"`
	// Temperature optionally overrides sampling temperature.
	Temperature *float64 `json:"temperature,omitempty"`
}

// TranscriptionSegment represents a timed segment in a transcript when provided.
type TranscriptionSegment struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}

// TranscriptionResponse holds the transcript returned by a Transcriber.
type TranscriptionResponse struct {
	Text     string                 `json:"text"`
	Language string                 `json:"language,omitempty"`
	Duration float64                `json:"duration,omitempty"`
	Segments []TranscriptionSegment `json:"segments,omitempty"`
	Model    string                 `json:"model,omitempty"`
	Provider string                 `json:"provider,omitempty"`
}

// Transcriber is implemented by providers capable of speech-to-text transcription.
type Transcriber interface {
	Transcribe(ctx context.Context, req TranscriptionRequest) (*TranscriptionResponse, error)
}

// SpeechRequest configures a text-to-speech synthesis call.
type SpeechRequest struct {
	// Text is the input text to synthesize into audio.
	Text string `json:"text"`
	// Model overrides the provider's default TTS model (e.g. "tts-1", "gpt-4o-mini-tts").
	Model string `json:"model,omitempty"`
	// Voice selects the voice name (e.g. "alloy", "nova").
	Voice string `json:"voice,omitempty"`
	// Format selects the output audio encoding (e.g. "mp3", "wav", "opus", "flac").
	Format string `json:"format,omitempty"`
	// Speed optionally scales playback speed (e.g. 0.25 to 4.0).
	Speed float64 `json:"speed,omitempty"`
	// Instructions optionally guides speaking style where supported.
	Instructions string `json:"instructions,omitempty"`
}

// SpeechResponse holds synthesized audio returned by a SpeechSynthesizer.
type SpeechResponse struct {
	Audio    []byte `json:"-"`
	MIME     string `json:"mime"`
	Format   string `json:"format,omitempty"`
	Model    string `json:"model,omitempty"`
	Provider string `json:"provider,omitempty"`
}

// SpeechSynthesizer is implemented by providers capable of text-to-speech synthesis.
type SpeechSynthesizer interface {
	Synthesize(ctx context.Context, req SpeechRequest) (*SpeechResponse, error)
}

// ImageRequest configures a text-to-image generation call.
type ImageRequest struct {
	// Prompt describes the image to generate.
	Prompt string `json:"prompt"`
	// Model overrides the provider's default image model (e.g. "gpt-image-1").
	Model string `json:"model,omitempty"`
	// N is the number of images to generate (default 1).
	N int `json:"n,omitempty"`
	// Size specifies dimensions (e.g. "1024x1024", "1536x1024").
	Size string `json:"size,omitempty"`
	// Quality specifies rendering quality (e.g. "low", "medium", "high", "auto").
	Quality string `json:"quality,omitempty"`
	// ResponseFormat requests "b64_json" or "url" when supported by the provider.
	ResponseFormat string `json:"response_format,omitempty"`
}

// GeneratedImage represents a single generated image.
type GeneratedImage struct {
	URL           string `json:"url,omitempty"`
	Data          string `json:"data,omitempty"` // base64-encoded image bytes
	MIME          string `json:"mime,omitempty"`
	RevisedPrompt string `json:"revised_prompt,omitempty"`
}

// ImageResponse holds generated images returned by an ImageGenerator.
type ImageResponse struct {
	Images   []GeneratedImage `json:"images"`
	Model    string           `json:"model,omitempty"`
	Provider string           `json:"provider,omitempty"`
}

// ImageGenerator is implemented by providers capable of generating images from text.
type ImageGenerator interface {
	GenerateImage(ctx context.Context, req ImageRequest) (*ImageResponse, error)
}
