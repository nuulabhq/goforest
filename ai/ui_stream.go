package ai

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/nuulabhq/goforest"
)

// WriteUIStream streams a *StreamTextResult over Server-Sent Events (SSE) using
// the AI SDK UI Message Stream v1 JSON wire format (compatible with useChat() and
// standard EventSource / fetch streaming clients).
func WriteUIStream(w http.ResponseWriter, stream *StreamTextResult) error {
	if stream == nil {
		return fmt.Errorf("ai: stream is nil")
	}

	if !stream.options.enabled(StreamFullView) {
		return fmt.Errorf("ai: UI streaming requires StreamFullView")
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	h.Set("X-Vercel-AI-UI-Message-Stream", "v1")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	writeEvent := func(payload any) error {
		b, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	msgID := newStreamID("msg")
	textID := newStreamID("txt")
	reasonID := newStreamID("rsn")
	textOpen := false
	reasonOpen := false

	closeText := func() error {
		if !textOpen {
			return nil
		}
		textOpen = false
		return writeEvent(map[string]any{"type": "text-end", "id": textID})
	}
	closeReasoning := func() error {
		if !reasonOpen {
			return nil
		}
		reasonOpen = false
		return writeEvent(map[string]any{"type": "reasoning-end", "id": reasonID})
	}

	if err := writeEvent(map[string]any{"type": "start", "messageId": msgID}); err != nil {
		stream.Close()
		return err
	}

	for part := range stream.FullStream {
		switch part.Type {
		case StreamPartReasoningDelta:
			if err := closeText(); err != nil {
				stream.Close()
				return err
			}
			if !reasonOpen {
				reasonOpen = true
				if err := writeEvent(map[string]any{"type": "reasoning-start", "id": reasonID}); err != nil {
					stream.Close()
					return err
				}
			}
			if err := writeEvent(map[string]any{"type": "reasoning-delta", "id": reasonID, "delta": part.Text}); err != nil {
				stream.Close()
				return err
			}

		case StreamPartTextDelta:
			if err := closeReasoning(); err != nil {
				stream.Close()
				return err
			}
			if !textOpen {
				textOpen = true
				if err := writeEvent(map[string]any{"type": "text-start", "id": textID}); err != nil {
					stream.Close()
					return err
				}
			}
			if err := writeEvent(map[string]any{"type": "text-delta", "id": textID, "delta": part.Text}); err != nil {
				stream.Close()
				return err
			}

		case StreamPartToolCall:
			if err := closeReasoning(); err != nil {
				stream.Close()
				return err
			}
			if err := closeText(); err != nil {
				stream.Close()
				return err
			}
			if part.ToolCall != nil {
				var input any
				if len(part.ToolCall.Arguments) > 0 {
					_ = json.Unmarshal(part.ToolCall.Arguments, &input)
				}
				if err := writeEvent(map[string]any{
					"type":       "tool-input-available",
					"toolCallId": part.ToolCall.ID,
					"toolName":   part.ToolCall.Name,
					"input":      input,
				}); err != nil {
					stream.Close()
					return err
				}
			}

		case StreamPartToolResult:
			if part.ToolResult != nil {
				ev := map[string]any{
					"type":       "tool-output-available",
					"toolCallId": part.ToolResult.ToolCallID,
					"toolName":   part.ToolName,
					"output":     part.ToolResult.Content,
				}
				if part.ToolResult.Error != "" {
					ev["type"] = "tool-output-error"
					ev["errorText"] = part.ToolResult.Error
				}
				if err := writeEvent(ev); err != nil {
					stream.Close()
					return err
				}
			}

		case StreamPartToolApprovalRequest:
			if err := closeReasoning(); err != nil {
				stream.Close()
				return err
			}
			if err := closeText(); err != nil {
				stream.Close()
				return err
			}
			if part.Approval != nil {
				if err := writeEvent(map[string]any{
					"type":       "tool-approval-request",
					"toolCallId": part.Approval.ToolCall.ID,
					"toolName":   part.Approval.ToolCall.Name,
					"reason":     part.Approval.Reason,
				}); err != nil {
					stream.Close()
					return err
				}
			}

		case StreamPartPartialObject:
			if err := writeEvent(map[string]any{
				"type":   "data-object",
				"object": json.RawMessage(part.Object),
			}); err != nil {
				stream.Close()
				return err
			}

		case StreamPartStepFinish:
			if err := closeReasoning(); err != nil {
				stream.Close()
				return err
			}
			if err := closeText(); err != nil {
				stream.Close()
				return err
			}
			ev := map[string]any{
				"type":         "finish-step",
				"finishReason": part.FinishReason,
				"usage":        part.Usage,
			}
			if part.Step != nil && part.Step.CostUSD > 0 {
				ev["costUsd"] = part.Step.CostUSD
			}
			if err := writeEvent(ev); err != nil {
				stream.Close()
				return err
			}

		case StreamPartError:
			if err := closeReasoning(); err != nil {
				stream.Close()
				return err
			}
			if err := closeText(); err != nil {
				stream.Close()
				return err
			}
			errText := "unknown error"
			if part.Error != nil {
				errText = part.Error.Error()
			}
			if err := writeEvent(map[string]any{
				"type":      "error",
				"errorText": errText,
			}); err != nil {
				stream.Close()
				return err
			}

		case StreamPartFinish:
			if err := closeReasoning(); err != nil {
				stream.Close()
				return err
			}
			if err := closeText(); err != nil {
				stream.Close()
				return err
			}
			ev := map[string]any{
				"type":         "finish",
				"finishReason": part.FinishReason,
				"stoppedBy":    part.StoppedBy,
				"usage":        part.Usage,
			}
			if final, _ := stream.Wait(); final != nil && final.CostUSD > 0 {
				ev["costUsd"] = final.CostUSD
			}
			if err := writeEvent(ev); err != nil {
				stream.Close()
				return err
			}
		}
	}

	if stream.TruncatedViews()&StreamFullView != 0 {
		if err := writeEvent(map[string]any{"type": "error", "errorText": "Stream buffer limit reached"}); err != nil {
			return err
		}
		return fmt.Errorf("ai: full stream buffer limit reached")
	}
	_, err := fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
	return err
}

// PipeUIStream streams a *StreamTextResult directly into a Forest HTTP *forest.Ctx response.
func PipeUIStream(c *forest.Ctx, stream *StreamTextResult) error {
	return WriteUIStream(c.Response(), stream)
}

func newStreamID(prefix string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}
