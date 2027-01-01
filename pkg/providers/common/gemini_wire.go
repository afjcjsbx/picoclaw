package common

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers/protocoltypes"
)

// --- Gemini wire types ---

// GeminiContent is the wire representation of a conversation turn.
type GeminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []GeminiPart `json:"parts"`
}

// GeminiPart is a single content part in a Gemini message.
type GeminiPart struct {
	Text                  string                  `json:"text,omitempty"`
	Thought               bool                    `json:"thought,omitempty"`
	ThoughtSignature      string                  `json:"thoughtSignature,omitempty"`
	ThoughtSignatureSnake string                  `json:"thought_signature,omitempty"`
	InlineData            *GeminiInlineData       `json:"inlineData,omitempty"`
	FunctionCall          *GeminiFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse      *GeminiFunctionResponse `json:"functionResponse,omitempty"`
}

// GeminiInlineData wraps base64-encoded binary data for Gemini. Data is a
// string for values already in memory, or a *StreamedFile when the bytes are
// streamed from a file media ref.
type GeminiInlineData struct {
	MIMEType    string `json:"mimeType"`
	Data        any    `json:"data"`
	DisplayName string `json:"displayName,omitempty"`
}

// GeminiFunctionCall represents a model's request to call a tool.
type GeminiFunctionCall struct {
	ID   string         `json:"id,omitempty"`
	Name string         `json:"name"`
	Args map[string]any `json:"args,omitempty"`
}

// GeminiFunctionResponse carries a tool's output back to the model.
type GeminiFunctionResponse struct {
	ID       string                       `json:"id,omitempty"`
	Name     string                       `json:"name"`
	Response map[string]any               `json:"response"`
	Parts    []GeminiFunctionResponsePart `json:"parts,omitempty"`
}

// GeminiFunctionResponsePart is an inline data part inside a function response.
type GeminiFunctionResponsePart struct {
	InlineData *GeminiInlineData `json:"inlineData,omitempty"`
}

// GeminiTool declares available function tools to the model.
type GeminiTool struct {
	FunctionDeclarations []GeminiFunctionDeclaration `json:"functionDeclarations"`
}

// GeminiFunctionDeclaration describes a callable function.
type GeminiFunctionDeclaration struct {
	Name                 string `json:"name"`
	Description          string `json:"description,omitempty"`
	Parameters           any    `json:"parameters,omitempty"`
	ParametersJSONSchema any    `json:"parametersJsonSchema,omitempty"`
}

// GeminiGenerateContentResponse is the response body for generateContent and
// streamGenerateContent calls.
type GeminiGenerateContentResponse struct {
	Candidates []struct {
		Content struct {
			Role  string       `json:"role"`
			Parts []GeminiPart `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	UsageMetadata struct {
		PromptTokenCount     int `json:"promptTokenCount"`
		CandidatesTokenCount int `json:"candidatesTokenCount"`
		ThoughtsTokenCount   int `json:"thoughtsTokenCount"`
		TotalTokenCount      int `json:"totalTokenCount"`
	} `json:"usageMetadata"`
}

// --- Helpers ---

// ExtractPartThoughtSignature returns the first non-empty thought signature,
// preferring the camelCase form but accepting the snake_case fallback.
func ExtractPartThoughtSignature(thoughtSignature, thoughtSignatureSnake string) string {
	if thoughtSignature != "" {
		return thoughtSignature
	}
	return thoughtSignatureSnake
}

// NormalizeGeminiFinishReason maps a Gemini finishReason value to a canonical
// internal reason string.
func NormalizeGeminiFinishReason(reason string, toolCalls int) string {
	if toolCalls > 0 {
		return "tool_calls"
	}
	switch strings.ToUpper(strings.TrimSpace(reason)) {
	case "MAX_TOKENS":
		return "length"
	case "", "STOP":
		return "stop"
	default:
		return strings.ToLower(strings.TrimSpace(reason))
	}
}

// --- Streaming idle timeout ---

// WithStreamingReadIdleTimeout wraps body so that any read that takes longer
// than timeout returns an error and closes the underlying reader.
func WithStreamingReadIdleTimeout(body io.ReadCloser, timeout time.Duration) io.ReadCloser {
	if body == nil || timeout <= 0 {
		return body
	}
	return &StreamingReadIdleTimeoutBody{body: body, timeout: timeout}
}

// StreamingReadIdleTimeoutBody times out individual Read calls.
type StreamingReadIdleTimeoutBody struct {
	body    io.ReadCloser
	timeout time.Duration
}

func (b *StreamingReadIdleTimeoutBody) Read(p []byte) (int, error) {
	timedOut := make(chan struct{})
	timer := time.AfterFunc(b.timeout, func() {
		close(timedOut)
		_ = b.body.Close()
	})
	n, err := b.body.Read(p)
	if !timer.Stop() {
		<-timedOut
		return n, fmt.Errorf("stream idle timeout after %s", b.timeout)
	}
	return n, err
}

func (b *StreamingReadIdleTimeoutBody) Close() error {
	return b.body.Close()
}

// --- Content builder ---

// GeminiMediaFns holds provider-specific callbacks for handling media
// attachments in Gemini wire-format messages. Pass nil to BuildGeminiContents
// when the provider does not support media (e.g. Antigravity).
type GeminiMediaFns struct {
	BuildInlineMediaParts func(media []string) []GeminiPart
	BuildFunctionResponse func(toolName, toolCallID, content string, media []string) *GeminiFunctionResponse
}

// BuildGeminiContents converts messages to the Gemini wire-format contents
// array and system prompt parts. toolCallNames is updated in-place with
// id→name mappings for tool call resolution.
//
// When mediaFns is nil, media attachments in messages are silently dropped.
//
// The returned systemParts contains one GeminiPart per system message in
// order; callers assembling a single systemInstruction should use all parts.
func BuildGeminiContents(
	messages []Message,
	toolCallNames map[string]string,
	mediaFns *GeminiMediaFns,
) (contents []GeminiContent, systemParts []GeminiPart) {
	for _, msg := range messages {
		switch msg.Role {
		case "system":
			if strings.TrimSpace(msg.Content) != "" {
				systemParts = append(systemParts, GeminiPart{Text: msg.Content})
			}

		case "user":
			if msg.ToolCallID != "" {
				toolName := ResolveToolResponseName(msg.ToolCallID, toolCallNames)
				var fr *GeminiFunctionResponse
				if mediaFns != nil {
					fr = mediaFns.BuildFunctionResponse(toolName, msg.ToolCallID, msg.Content, msg.Media)
				} else {
					fr = &GeminiFunctionResponse{
						Name:     toolName,
						Response: map[string]any{"result": msg.Content},
					}
				}
				contents = append(contents, GeminiContent{
					Role:  "user",
					Parts: []GeminiPart{{FunctionResponse: fr}},
				})
				continue
			}

			parts := make([]GeminiPart, 0, 1+len(msg.Media))
			if strings.TrimSpace(msg.Content) != "" {
				parts = append(parts, GeminiPart{Text: msg.Content})
			}
			if mediaFns != nil {
				parts = append(parts, mediaFns.BuildInlineMediaParts(msg.Media)...)
			}
			if len(parts) > 0 {
				contents = append(contents, GeminiContent{Role: "user", Parts: parts})
			}

		case "assistant":
			content := GeminiContent{Role: "model"}
			if strings.TrimSpace(msg.Content) != "" {
				content.Parts = append(content.Parts, GeminiPart{Text: msg.Content})
			}
			for _, tc := range msg.ToolCalls {
				toolName, toolArgs, thoughtSignature := NormalizeStoredToolCall(tc)
				if toolName == "" {
					continue
				}
				if tc.ID != "" {
					toolCallNames[tc.ID] = toolName
				}
				part := GeminiPart{
					FunctionCall: &GeminiFunctionCall{
						ID:   tc.ID,
						Name: toolName,
						Args: toolArgs,
					},
				}
				if thoughtSignature != "" {
					part.ThoughtSignature = thoughtSignature
					part.ThoughtSignatureSnake = thoughtSignature
				}
				content.Parts = append(content.Parts, part)
			}
			if len(content.Parts) > 0 {
				contents = append(contents, content)
			}

		case "tool":
			toolName := ResolveToolResponseName(msg.ToolCallID, toolCallNames)
			var fr *GeminiFunctionResponse
			if mediaFns != nil {
				fr = mediaFns.BuildFunctionResponse(toolName, msg.ToolCallID, msg.Content, msg.Media)
			} else {
				fr = &GeminiFunctionResponse{
					Name:     toolName,
					Response: map[string]any{"result": msg.Content},
				}
			}
			contents = append(contents, GeminiContent{
				Role:  "user",
				Parts: []GeminiPart{{FunctionResponse: fr}},
			})
		}
	}
	return contents, systemParts
}

// --- SSE stream parser ---

// ParseGeminiSSEBody parses a Gemini-format SSE response stream.
//
// extractChunk is called for each "data: ..." SSE line:
//   - return a non-nil response and nil error to process the chunk
//   - return nil and nil to skip the line silently
//   - return nil and a non-nil error to abort with that error
//
// onChunk, if non-nil, is called with cumulative content after each chunk.
// ctx may be nil, in which case cancellation is not checked.
func ParseGeminiSSEBody(
	ctx context.Context,
	reader io.Reader,
	extractChunk func(data string) (*GeminiGenerateContentResponse, error),
	onChunk func(StreamChunk),
) (*LLMResponse, error) {
	var contentBuilder strings.Builder
	var reasoningBuilder strings.Builder
	var finishReason string
	var usage *UsageInfo

	toolCallsByID := make(map[string]ToolCall)
	toolCallOrder := make([]string, 0)

	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 1024*1024), 10*1024*1024)
	for scanner.Scan() {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}

		line := scanner.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data: "))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			break
		}

		chunk, err := extractChunk(data)
		if err != nil {
			return nil, err
		}
		if chunk == nil {
			continue
		}

		for _, candidate := range chunk.Candidates {
			for _, part := range candidate.Content.Parts {
				if part.Text != "" {
					if part.Thought {
						reasoningBuilder.WriteString(part.Text)
						if onChunk != nil {
							onChunk(StreamChunk{ReasoningContent: reasoningBuilder.String()})
						}
					} else {
						contentBuilder.WriteString(part.Text)
						if onChunk != nil {
							onChunk(StreamChunk{Content: contentBuilder.String()})
						}
					}
				}
				if part.FunctionCall != nil {
					tc := buildGeminiToolCallFromPart(part)
					if strings.TrimSpace(tc.Name) == "" {
						continue
					}

					key := strings.TrimSpace(part.FunctionCall.ID)
					if key == "" {
						if len(toolCallOrder) > 0 {
							lastKey := toolCallOrder[len(toolCallOrder)-1]
							if lastTC, exists := toolCallsByID[lastKey]; exists && lastTC.Name == tc.Name {
								key = lastKey
							}
						}
						if key == "" {
							tc.ID = protocoltypes.FallbackToolCallID(tc, len(toolCallOrder))
							key = tc.ID
						}
					}

					tc.ID = key
					if _, exists := toolCallsByID[key]; !exists {
						toolCallOrder = append(toolCallOrder, key)
					}
					toolCallsByID[key] = tc
				}
			}
			if candidate.FinishReason != "" {
				finishReason = candidate.FinishReason
			}
		}

		if chunk.UsageMetadata.TotalTokenCount > 0 {
			usage = &UsageInfo{
				PromptTokens:     chunk.UsageMetadata.PromptTokenCount,
				CompletionTokens: chunk.UsageMetadata.CandidatesTokenCount + chunk.UsageMetadata.ThoughtsTokenCount,
				TotalTokens:      chunk.UsageMetadata.TotalTokenCount,
				ReasoningTokens:  chunk.UsageMetadata.ThoughtsTokenCount,
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("streaming read error: %w", err)
	}

	toolCalls := make([]ToolCall, 0, len(toolCallOrder))
	for _, key := range toolCallOrder {
		toolCalls = append(toolCalls, toolCallsByID[key])
	}

	return &LLMResponse{
		Content:          contentBuilder.String(),
		ReasoningContent: reasoningBuilder.String(),
		ToolCalls:        toolCalls,
		FinishReason:     NormalizeGeminiFinishReason(finishReason, len(toolCalls)),
		Usage:            usage,
	}, nil
}

func buildGeminiToolCallFromPart(part GeminiPart) ToolCall {
	if part.FunctionCall == nil {
		return ToolCall{}
	}
	args := part.FunctionCall.Args
	if args == nil {
		args = make(map[string]any)
	}
	argsJSON, _ := json.Marshal(args)
	thoughtSignature := ExtractPartThoughtSignature(part.ThoughtSignature, part.ThoughtSignatureSnake)

	toolCall := ToolCall{
		ID:               part.FunctionCall.ID,
		Name:             part.FunctionCall.Name,
		Arguments:        args,
		ThoughtSignature: thoughtSignature,
		Function: &FunctionCall{
			Name:             part.FunctionCall.Name,
			Arguments:        string(argsJSON),
			ThoughtSignature: thoughtSignature,
		},
	}

	if thoughtSignature != "" {
		toolCall.ExtraContent = &ExtraContent{
			Google: &GoogleExtra{ThoughtSignature: thoughtSignature},
		}
	}

	return toolCall
}
