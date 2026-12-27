// Package openai_responses_common provides shared utilities for providers
// that use the OpenAI Responses API (e.g., Azure, Codex).
package openai_responses_common

import (
	"encoding/json"
	"io"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/providers/common"
	"github.com/afjcjsbx/picoclaw/pkg/providers/protocoltypes"
)

// Response status values returned by the Responses API.
const (
	ResponseStatusCompleted  = "completed"
	ResponseStatusIncomplete = "incomplete"
	ResponseStatusFailed     = "failed"
	ResponseStatusCancelled  = "cancelled" //nolint:misspell // value from the Responses API
)

// Request is the subset of the Responses API request body used by PicoClaw.
// It intentionally contains only the fields the agent sets, which keeps the
// binary free of the generated OpenAI SDK types.
type Request struct {
	Model           string     `json:"model"`
	Input           []any      `json:"input"`
	Instructions    string     `json:"instructions,omitempty"`
	Store           bool       `json:"store"`
	Tools           []any      `json:"tools,omitempty"`
	ToolChoice      string     `json:"tool_choice,omitempty"`
	MaxOutputTokens *int       `json:"max_output_tokens,omitempty"`
	Temperature     *float64   `json:"temperature,omitempty"`
	TopP            *float64   `json:"top_p,omitempty"`
	PromptCacheKey  string     `json:"prompt_cache_key,omitempty"`
	Reasoning       *Reasoning `json:"reasoning,omitempty"`
	Stream          bool       `json:"stream,omitempty"`
}

// Reasoning carries the reasoning effort for reasoning models.
type Reasoning struct {
	Effort string `json:"effort"`
}

// Input item types. Their JSON shapes match the Responses API input items.

type messageInput struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type contentMessageInput struct {
	Role    string `json:"role"`
	Content []any  `json:"content"`
}

type functionCallInput struct {
	Arguments string `json:"arguments"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
}

type functionCallOutputInput struct {
	Output string `json:"output"`
	CallID string `json:"call_id"`
	Type   string `json:"type"`
}

type reasoningInput struct {
	ID               string             `json:"id"`
	Summary          []reasoningSummary `json:"summary"`
	EncryptedContent string             `json:"encrypted_content,omitempty"`
	Type             string             `json:"type"`
}

type reasoningSummary struct {
	Text string `json:"text"`
	Type string `json:"type"`
}

// Content part types used by multipart input messages.

type textContent struct {
	Text string `json:"text"`
	Type string `json:"type"`
}

type imageContent struct {
	Detail   string `json:"detail"`
	ImageURL string `json:"image_url"`
	Type     string `json:"type"`
}

type inputAudio struct {
	Data   string `json:"data"`
	Format string `json:"format"`
}

type inputAudioContent struct {
	InputAudio inputAudio `json:"input_audio"`
	Type       string     `json:"type"`
}

// Tool types.

type functionTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
	Strict      bool           `json:"strict"`
	Type        string         `json:"type"`
}

type webSearchTool struct {
	Type string `json:"type"`
}

// Response is the subset of the Responses API response object used by PicoClaw.
type Response struct {
	ID     string         `json:"id"`
	Status string         `json:"status"`
	Output []OutputItem   `json:"output"`
	Usage  *Usage         `json:"usage"`
	Error  *ResponseError `json:"error"`
}

// OutputItem is one entry of the response output array. Fields are shared
// across item types; consumers switch on Type.
type OutputItem struct {
	ID               string          `json:"id"`
	Type             string          `json:"type"`
	Content          []OutputContent `json:"content"`
	CallID           string          `json:"call_id"`
	Name             string          `json:"name"`
	Arguments        json.RawMessage `json:"arguments"`
	Summary          []OutputSummary `json:"summary"`
	EncryptedContent string          `json:"encrypted_content"`
}

// OutputContent is a content part of a message output item.
type OutputContent struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Refusal string `json:"refusal"`
}

// OutputSummary is a reasoning summary entry. Only the text is used.
type OutputSummary struct {
	Text string `json:"text"`
}

// Usage is the token accounting returned by the Responses API.
type Usage struct {
	InputTokens        int64 `json:"input_tokens"`
	OutputTokens       int64 `json:"output_tokens"`
	TotalTokens        int64 `json:"total_tokens"`
	InputTokensDetails struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	OutputTokensDetails struct {
		ReasoningTokens int64 `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

// Info converts the wire usage to the canonical shape. It returns nil when the
// response carried no total, matching the previous inline conversion.
func (u *Usage) Info() *protocoltypes.UsageInfo {
	if u == nil || u.TotalTokens <= 0 {
		return nil
	}
	return &protocoltypes.UsageInfo{
		PromptTokens:     int(u.InputTokens),
		CompletionTokens: int(u.OutputTokens),
		TotalTokens:      int(u.TotalTokens),
		CacheReadTokens:  int(u.InputTokensDetails.CachedTokens),
		ReasoningTokens:  int(u.OutputTokensDetails.ReasoningTokens),
	}
}

// ResponseError is the error object of a failed response.
type ResponseError struct {
	Message string `json:"message"`
}

// TranslateMessages converts internal Message entries to the OpenAI Responses API
// input format. System messages are joined into instructions (returned separately),
// user/assistant/tool messages become input items.
// Supports multipart media (images, audio).
func TranslateMessages(messages []protocoltypes.Message) (input []any, instructions string) {
	input = make([]any, 0, len(messages))

	for _, msg := range messages {
		switch msg.Role {
		case "system":
			if msg.Content == "" {
				continue
			}
			if instructions != "" {
				instructions += "\n\n"
			}
			instructions += msg.Content
		case "user":
			if msg.ToolCallID != "" {
				input = append(input, functionCallOutputInput{
					Output: msg.Content,
					CallID: msg.ToolCallID,
					Type:   "function_call_output",
				})
			} else if len(msg.Media) > 0 {
				input = append(input, contentMessageInput{
					Role:    "user",
					Content: BuildMultipartContent(msg.Content, msg.Media),
				})
			} else {
				input = append(input, messageInput{Role: "user", Content: msg.Content})
			}
		case "assistant":
			if len(msg.ToolCalls) > 0 {
				input = appendReasoningItems(input, msg.ToolCalls)
				if msg.Content != "" {
					input = append(input, messageInput{Role: "assistant", Content: msg.Content})
				}
				for _, tc := range msg.ToolCalls {
					name, args, ok := ResolveToolCall(tc)
					if !ok {
						continue
					}
					input = append(input, functionCallInput{
						Arguments: args,
						CallID:    tc.ID,
						Name:      name,
						Type:      "function_call",
					})
				}
			} else if msg.Content != "" { // an assistant turn with no text and no tool calls carries nothing
				input = append(input, messageInput{Role: "assistant", Content: msg.Content})
			}
		case "tool":
			input = append(input, functionCallOutputInput{
				Output: msg.Content,
				CallID: msg.ToolCallID,
				Type:   "function_call_output",
			})
		}
	}

	return input, instructions
}

// appendReasoningItems replays the reasoning items stored on tool calls, which
// the model needs back with the tool outputs when responses are not stored.
func appendReasoningItems(input []any, toolCalls []protocoltypes.ToolCall) []any {
	for _, tc := range toolCalls {
		if tc.ExtraContent == nil || tc.ExtraContent.OpenAI == nil {
			continue
		}
		for _, r := range tc.ExtraContent.OpenAI.ReasoningItems {
			summary := make([]reasoningSummary, 0, len(r.Summary))
			for _, text := range r.Summary {
				summary = append(summary, reasoningSummary{Text: text, Type: "summary_text"})
			}
			input = append(input, reasoningInput{
				ID:               r.ID,
				Summary:          summary,
				EncryptedContent: r.EncryptedContent,
				Type:             "reasoning",
			})
		}
	}
	return input
}

// BuildMultipartContent constructs content parts from text and inline image
// and audio data URLs.
func BuildMultipartContent(text string, media []string) []any {
	parts := make([]any, 0, 1+len(media))

	if text != "" {
		parts = append(parts, textContent{Text: text, Type: "input_text"})
	}

	for _, mediaURL := range media {
		if strings.HasPrefix(mediaURL, "data:image/") {
			parts = append(parts, imageContent{
				Detail:   "auto",
				ImageURL: mediaURL,
				Type:     "input_image",
			})
		} else if format, data, ok := common.ParseDataAudioURL(mediaURL); ok {
			parts = append(parts, inputAudioContent{
				InputAudio: inputAudio{
					Data:   data,
					Format: format,
				},
				Type: "input_audio",
			})
		}
	}

	return parts
}

// ResolveToolCall extracts the function name and JSON arguments string from a ToolCall.
// Returns ok=false if the tool call has no name or if arguments fail to marshal.
func ResolveToolCall(tc protocoltypes.ToolCall) (name string, arguments string, ok bool) {
	name = tc.Name
	if name == "" && tc.Function != nil {
		name = tc.Function.Name
	}
	if name == "" {
		return "", "", false
	}

	if len(tc.Arguments) > 0 {
		argsJSON, err := json.Marshal(tc.Arguments)
		if err != nil {
			return "", "", false
		}
		return name, string(argsJSON), true
	}

	if tc.Function != nil && tc.Function.Arguments != "" {
		return name, tc.Function.Arguments, true
	}

	return name, "{}", true
}

// TranslateTools converts internal ToolDefinition entries to the OpenAI Responses API
// tool format. If enableWebSearch is true, a web_search tool is appended and any
// user-defined tool named "web_search" is skipped to avoid duplicates.
func TranslateTools(tools []protocoltypes.ToolDefinition, enableWebSearch bool) []any {
	capHint := len(tools)
	if enableWebSearch {
		capHint++
	}
	result := make([]any, 0, capHint)

	for _, t := range tools {
		if t.Type != "function" {
			continue
		}
		if enableWebSearch && strings.EqualFold(t.Function.Name, "web_search") {
			continue
		}
		ft := functionTool{
			Name:       t.Function.Name,
			Parameters: t.Function.Parameters,
			Type:       "function",
		}
		if t.Function.Description != "" {
			ft.Description = t.Function.Description
		}
		result = append(result, ft)
	}

	if enableWebSearch {
		result = append(result, webSearchTool{Type: "web_search"})
	}

	return result
}

// ParseResponseBody parses an OpenAI Responses API JSON body into an LLMResponse.
// Handles output item types: "message" (output_text + refusal), "function_call", and "reasoning".
func ParseResponseBody(body io.Reader) (*protocoltypes.LLMResponse, error) {
	var apiResp Response
	if err := json.NewDecoder(body).Decode(&apiResp); err != nil {
		return nil, err
	}

	return parseResponse(&apiResp), nil
}

// ParseResponseFromStruct converts a decoded Response into an LLMResponse.
// Used by providers that receive the Response struct directly (e.g., via streaming).
func ParseResponseFromStruct(resp *Response) *protocoltypes.LLMResponse {
	return parseResponse(resp)
}

// parseResponse is the shared implementation for extracting LLMResponse fields
// from a decoded Response.
func parseResponse(apiResp *Response) *protocoltypes.LLMResponse {
	var content strings.Builder
	var reasoningContent strings.Builder
	var toolCalls []protocoltypes.ToolCall
	var reasoningItems []protocoltypes.OpenAIReasoningItem

	for _, item := range apiResp.Output {
		switch item.Type {
		case "message":
			for _, c := range item.Content {
				switch c.Type {
				case "output_text":
					content.WriteString(c.Text)
				case "refusal":
					content.WriteString(c.Refusal)
				}
			}
		case "function_call":
			arguments := decodeArguments(item.Arguments)
			toolCalls = append(toolCalls, protocoltypes.ToolCall{
				ID:        item.CallID,
				Name:      item.Name,
				Arguments: arguments,
			})
		case "reasoning":
			for _, s := range item.Summary {
				reasoningContent.WriteString(s.Text)
			}
			// Only items with encrypted content can be replayed without server-side state.
			if item.EncryptedContent != "" {
				r := protocoltypes.OpenAIReasoningItem{ID: item.ID, EncryptedContent: item.EncryptedContent}
				for _, s := range item.Summary {
					r.Summary = append(r.Summary, s.Text)
				}
				reasoningItems = append(reasoningItems, r)
			}
		}
	}
	// Reasoning only has to travel with tool calls; the first call carries it for the whole turn.
	if len(reasoningItems) > 0 && len(toolCalls) > 0 {
		toolCalls[0].ExtraContent = &protocoltypes.ExtraContent{
			OpenAI: &protocoltypes.OpenAIExtra{ReasoningItems: reasoningItems},
		}
	}

	finishReason := "stop"
	if len(toolCalls) > 0 {
		finishReason = "tool_calls"
	}
	switch apiResp.Status {
	case ResponseStatusIncomplete:
		finishReason = "length"
	case ResponseStatusFailed:
		finishReason = "error"
	case ResponseStatusCancelled:
		finishReason = "canceled"
	}

	usage := apiResp.Usage.Info()

	return &protocoltypes.LLMResponse{
		Content:          content.String(),
		ReasoningContent: reasoningContent.String(),
		ToolCalls:        toolCalls,
		FinishReason:     finishReason,
		Usage:            usage,
	}
}

// decodeArguments turns a function_call arguments field into a map. The API
// sends a JSON string, but some compatible gateways send an object directly.
func decodeArguments(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return map[string]any{"raw": ""}
	}

	var encoded string
	if err := json.Unmarshal(raw, &encoded); err == nil {
		var args map[string]any
		if err := json.Unmarshal([]byte(encoded), &args); err != nil {
			return map[string]any{"raw": encoded}
		}
		return args
	}

	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil {
		return map[string]any{"raw": string(raw)}
	}
	return args
}
