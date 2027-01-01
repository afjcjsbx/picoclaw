// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

// Package common provides shared utilities used by multiple LLM provider
// implementations (openai_compat, azure, etc.).
package common

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers/protocoltypes"
	"github.com/afjcjsbx/picoclaw/pkg/redact"
)

// Re-export protocol types used across providers.
type (
	ToolCall               = protocoltypes.ToolCall
	FunctionCall           = protocoltypes.FunctionCall
	LLMResponse            = protocoltypes.LLMResponse
	StreamChunk            = protocoltypes.StreamChunk
	UsageInfo              = protocoltypes.UsageInfo
	Message                = protocoltypes.Message
	ToolDefinition         = protocoltypes.ToolDefinition
	ToolFunctionDefinition = protocoltypes.ToolFunctionDefinition
	ExtraContent           = protocoltypes.ExtraContent
	GoogleExtra            = protocoltypes.GoogleExtra
	ReasoningDetail        = protocoltypes.ReasoningDetail
)

const (
	DefaultRequestTimeout = 120 * time.Second

	providerMaxIdleConns        = 4
	providerMaxIdleConnsPerHost = 2
	providerIdleConnTimeout     = 30 * time.Second
)

// SessionOptionKey is the LLM options key carrying the stable conversation
// session key, for providers that tag requests with a per-conversation header.
const SessionOptionKey = "session_key"

// SessionHeader tags requests with the conversation session key, for gateways
// that route or cache per conversation. The zero value is disabled.
type SessionHeader struct {
	Name     string // header to set; empty disables
	Fallback string // used when options carry no session key (summaries, subagents, ...)
	MaxLen   int    // longest value the gateway accepts; longer ones are truncated, 0 = no limit
}

// Apply sets the header from options[SessionOptionKey], else Fallback. A value
// already present (e.g. from custom_headers) is never overwritten. The value
// is reduced to visible ASCII because net/http rejects the whole request on an
// invalid header value.
func (s SessionHeader) Apply(h http.Header, options map[string]any) {
	if s.Name == "" || h.Get(s.Name) != "" {
		return
	}
	key, _ := options[SessionOptionKey].(string)
	if strings.TrimSpace(key) == "" {
		key = s.Fallback
	}
	key = strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return '_'
		}
		return r
	}, strings.TrimSpace(key))
	if s.MaxLen > 0 && len(key) > s.MaxLen {
		key = key[:s.MaxLen] // ASCII only after the Map above, so a byte cut is safe
	}
	if key != "" {
		h.Set(s.Name, key)
	}
}

// SetOpenRouterAttribution adds OpenRouter app attribution headers
// (https://openrouter.ai/docs/app-attribution) when req targets openrouter.ai,
// so PicoClaw shows up in OpenRouter rankings and analytics. Call it before
// applying user custom headers so those can still override these defaults.
func SetOpenRouterAttribution(req *http.Request) {
	if req == nil || req.URL == nil || !strings.EqualFold(req.URL.Hostname(), "openrouter.ai") {
		return
	}
	req.Header.Set("Http-Referer", "https://github.com/afjcjsbx/picoclaw")
	req.Header.Set("X-Openrouter-Title", "PicoClaw")
	req.Header.Set("X-Openrouter-Categories", "personal-agent,cli-agent")
}

// newBoundedTransport returns a transport with a small idle-connection pool.
// It clones http.DefaultTransport to preserve TLS, HTTP/2 and dial timeouts.
func newBoundedTransport() *http.Transport {
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = base.Clone()
	} else {
		tr = &http.Transport{Proxy: http.ProxyFromEnvironment}
	}
	tr.MaxIdleConns = providerMaxIdleConns
	tr.MaxIdleConnsPerHost = providerMaxIdleConnsPerHost
	tr.IdleConnTimeout = providerIdleConnTimeout
	return tr
}

// NewHTTPClient creates an *http.Client with an optional proxy and the default timeout.
func NewHTTPClient(proxy string) *http.Client {
	client := &http.Client{
		Timeout:   DefaultRequestTimeout,
		Transport: newBoundedTransport(),
	}
	if proxy != "" {
		parsed, err := url.Parse(proxy)
		if err == nil {
			transport := client.Transport.(*http.Transport)
			transport.Proxy = http.ProxyURL(parsed)
		} else {
			log.Printf("common: invalid proxy URL %q: %v", proxy, err)
		}
	}
	return client
}

// --- Message serialization ---

// openaiMessage is the wire-format message for OpenAI-compatible APIs.
// It mirrors protocoltypes.Message but omits SystemParts, which is an
// internal field that would be unknown to third-party endpoints.
type openaiMessage struct {
	Role             string           `json:"role"`
	Content          string           `json:"content"`
	ReasoningContent string           `json:"reasoning_content,omitempty"`
	ToolCalls        []openaiToolCall `json:"tool_calls,omitempty"`
	ToolCallID       string           `json:"tool_call_id,omitempty"`
}

type openaiToolCall struct {
	ID           string              `json:"id"`
	Type         string              `json:"type,omitempty"`
	Function     *openaiFunctionCall `json:"function,omitempty"`
	ExtraContent *openaiExtraContent `json:"extra_content,omitempty"`
}

// openaiExtraContent carries provider-specific metadata on a tool call.
// Google/Gemini 3 requires the thought_signature to be echoed back inside
// extra_content.google.thought_signature on every functionCall part;
// sending it only under function.thought_signature is rejected with HTTP 400
// ("Function call is missing a thought_signature in functionCall parts").
type openaiExtraContent struct {
	Google *openaiGoogleExtra `json:"google,omitempty"`
}

type openaiGoogleExtra struct {
	ThoughtSignature string `json:"thought_signature,omitempty"`
}

type openaiFunctionCall struct {
	Name             string `json:"name"`
	Arguments        string `json:"arguments"`
	ThoughtSignature string `json:"thought_signature,omitempty"`
}

// GeminiThoughtSignatureSentinel is the documented escape hatch Google accepts
// in place of a real thought_signature. It is used when a functionCall part has
// no captured signature (for example when the tool call was produced by another
// provider and the turn later fell back to Gemini): Gemini 3 rejects such parts
// with HTTP 400 "Function call is missing a thought_signature in functionCall
// parts" unless this sentinel is echoed back.
//
// See https://ai.google.dev/gemini-api/docs/thought-signatures
const GeminiThoughtSignatureSentinel = "skip_thought_signature_validator"

// SerializeOptions tunes how messages are adapted to a specific endpoint.
type SerializeOptions struct {
	// GeminiThoughtSignatureFallback injects GeminiThoughtSignatureSentinel on
	// every functionCall part that has no captured thought_signature. Required
	// for Gemini 3 endpoints, which reject unsigned functionCall parts.
	GeminiThoughtSignatureFallback bool
}

// SerializeMessages converts internal Message structs to the OpenAI wire format.
//   - Strips SystemParts (unknown to third-party endpoints)
//   - Converts messages with Media to multipart content format (text + image_url,
//     video_url and input_audio parts). A Media entry may be a data URL or a
//     file media ref; the latter is streamed from disk when the request is sent
//   - Preserves ToolCallID, ToolCalls, and ReasoningContent for all messages
func SerializeMessages(messages []Message) []any {
	return SerializeMessagesWithOptions(messages, SerializeOptions{})
}

// SerializeMessagesWithOptions is SerializeMessages with endpoint-specific tuning.
func SerializeMessagesWithOptions(messages []Message, opts SerializeOptions) []any {
	out := make([]any, 0, len(messages))
	for _, m := range messages {
		toolCalls := serializeToolCalls(m.ToolCalls, opts)
		if len(m.Media) == 0 {
			out = append(out, openaiMessage{
				Role:             m.Role,
				Content:          m.Content,
				ReasoningContent: m.ReasoningContent,
				ToolCalls:        toolCalls,
				ToolCallID:       m.ToolCallID,
			})
			continue
		}

		// Multipart content format for messages with media
		parts := make([]map[string]any, 0, 1+len(m.Media))
		if m.Content != "" {
			parts = append(parts, map[string]any{
				"type": "text",
				"text": m.Content,
			})
		}
		for _, mediaURL := range m.Media {
			if ref, ok := ParseFileMediaRef(mediaURL); ok {
				if part := fileMediaPart(ref); part != nil {
					parts = append(parts, part)
				}
				continue
			}
			if part, ok := dataURLMediaPart(mediaURL); ok {
				parts = append(parts, part)
			}
		}

		msg := map[string]any{
			"role":    m.Role,
			"content": parts,
		}
		if m.ToolCallID != "" {
			msg["tool_call_id"] = m.ToolCallID
		}
		if len(toolCalls) > 0 {
			msg["tool_calls"] = toolCalls
		}
		if m.ReasoningContent != "" {
			msg["reasoning_content"] = m.ReasoningContent
		}
		out = append(out, msg)
	}
	return out
}

// dataURLMediaPart converts a data-URL Media entry into its chat-completions
// content part, or reports false when the entry is not a supported media URL.
func dataURLMediaPart(mediaURL string) (map[string]any, bool) {
	switch {
	case strings.HasPrefix(mediaURL, "data:video/"):
		return mediaWirePart(mediaWireVideo, "", mediaURL), true
	case strings.HasPrefix(mediaURL, "data:image/"):
		return mediaWirePart(mediaWireImage, "", mediaURL), true
	}
	format, data, ok := ParseDataAudioURL(mediaURL)
	if !ok {
		return nil, false
	}
	return mediaWirePart(mediaWireAudio, format, data), true
}

func serializeToolCalls(toolCalls []ToolCall, opts SerializeOptions) []openaiToolCall {
	if len(toolCalls) == 0 {
		return nil
	}

	out := make([]openaiToolCall, 0, len(toolCalls))
	for _, tc := range toolCalls {
		wireCall := openaiToolCall{
			ID:   tc.ID,
			Type: tc.Type,
		}

		// Resolve the Gemini 3 thought signature from every known location.
		// It must be echoed back inside extra_content.google.thought_signature
		// (Gemini rejects requests where it only appears under
		// function.thought_signature with HTTP 400).
		thoughtSignature := tc.ThoughtSignature
		if tc.Function != nil && tc.Function.ThoughtSignature != "" {
			thoughtSignature = tc.Function.ThoughtSignature
		}
		if thoughtSignature == "" && tc.ExtraContent != nil && tc.ExtraContent.Google != nil {
			thoughtSignature = tc.ExtraContent.Google.ThoughtSignature
		}

		// Gemini 3 rejects unsigned functionCall parts. When the call carries no
		// captured signature (e.g. it was produced by another provider and the
		// turn later fell back to Gemini), inject the documented sentinel so the
		// request is accepted instead of failing with HTTP 400.
		if thoughtSignature == "" && opts.GeminiThoughtSignatureFallback {
			thoughtSignature = GeminiThoughtSignatureSentinel
		}

		if tc.Function != nil {
			wireCall.Function = &openaiFunctionCall{
				Name:             tc.Function.Name,
				Arguments:        tc.Function.Arguments,
				ThoughtSignature: thoughtSignature,
			}
		} else if tc.Name != "" || len(tc.Arguments) > 0 || thoughtSignature != "" {
			argsJSON := "{}"
			if len(tc.Arguments) > 0 {
				if encoded, err := json.Marshal(tc.Arguments); err == nil {
					argsJSON = string(encoded)
				}
			}
			wireCall.Function = &openaiFunctionCall{
				Name:             tc.Name,
				Arguments:        argsJSON,
				ThoughtSignature: thoughtSignature,
			}
		}

		if thoughtSignature != "" {
			wireCall.ExtraContent = &openaiExtraContent{
				Google: &openaiGoogleExtra{ThoughtSignature: thoughtSignature},
			}
		}

		out = append(out, wireCall)
	}

	return out
}

// HasInlineAudio reports whether any message carries an inline audio part.
func HasInlineAudio(messages []Message) bool {
	for _, m := range messages {
		for _, mediaURL := range m.Media {
			if strings.HasPrefix(mediaURL, "data:audio/") {
				return true
			}
		}
	}
	return false
}

// ParseDataAudioURL extracts the format and base64 data from a data:audio/... URL.
func ParseDataAudioURL(mediaURL string) (format, data string, ok bool) {
	if !strings.HasPrefix(mediaURL, "data:audio/") {
		return "", "", false
	}

	payload := strings.TrimPrefix(mediaURL, "data:audio/")
	meta, data, found := strings.Cut(payload, ",")
	if !found {
		return "", "", false
	}

	format, _, _ = strings.Cut(meta, ";")
	format = normalizeAudioFormat(format)
	data = strings.TrimSpace(data)
	if format == "" || data == "" {
		return "", "", false
	}
	return format, data, true
}

// normalizeAudioFormat maps MIME subtypes to the short format names expected
// by OpenAI-compatible input_audio parts.
func normalizeAudioFormat(format string) string {
	format = strings.ToLower(strings.TrimSpace(format))
	switch format {
	case "mpeg", "mp3":
		return "mp3"
	case "x-wav", "wave", "x-pcm-wav", "vnd.wave":
		return "wav"
	case "x-m4a":
		return "m4a"
	default:
		return format
	}
}

// --- Response parsing ---

// WireUsage is an OpenAI-compatible usage object, including the prompt-cache
// breakdown that OpenAI and OpenRouter report under prompt_tokens_details and
// the reasoning split reported under completion_tokens_details.
type WireUsage struct {
	UsageInfo
	PromptTokensDetails *struct {
		CachedTokens     int `json:"cached_tokens"`
		CacheWriteTokens int `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

// Info converts u to a UsageInfo with the cache and reasoning breakdown filled
// in. Nil-safe.
func (u *WireUsage) Info() *UsageInfo {
	if u == nil {
		return nil
	}
	info := u.UsageInfo
	if d := u.PromptTokensDetails; d != nil {
		info.CacheReadTokens = d.CachedTokens
		info.CacheCreationTokens = d.CacheWriteTokens
	}
	if d := u.CompletionTokensDetails; d != nil {
		info.ReasoningTokens = d.ReasoningTokens
	}
	return &info
}

// ParseResponse parses a JSON chat completion response body into an LLMResponse.
func ParseResponse(body io.Reader) (*LLMResponse, error) {
	var apiResponse struct {
		Choices []struct {
			Message struct {
				Content          string            `json:"content"`
				ReasoningContent string            `json:"reasoning_content"`
				Reasoning        string            `json:"reasoning"`
				ReasoningDetails []ReasoningDetail `json:"reasoning_details"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function *struct {
						Name             string          `json:"name"`
						Arguments        json.RawMessage `json:"arguments"`
						ThoughtSignature string          `json:"thought_signature"`
					} `json:"function"`
					ExtraContent *struct {
						Google *struct {
							ThoughtSignature string `json:"thought_signature"`
						} `json:"google"`
						ToolFeedbackExplanation string `json:"tool_feedback_explanation"`
					} `json:"extra_content"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *WireUsage `json:"usage"`
	}

	if err := json.NewDecoder(body).Decode(&apiResponse); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	if len(apiResponse.Choices) == 0 {
		return &LLMResponse{
			Content:      "",
			FinishReason: "stop",
		}, nil
	}

	choice := apiResponse.Choices[0]
	toolCalls := make([]ToolCall, 0, len(choice.Message.ToolCalls))
	for _, tc := range choice.Message.ToolCalls {
		arguments := make(map[string]any)
		name := ""

		thoughtSignature := ""
		if tc.Function != nil {
			thoughtSignature = tc.Function.ThoughtSignature
		}
		if thoughtSignature == "" && tc.ExtraContent != nil && tc.ExtraContent.Google != nil {
			thoughtSignature = tc.ExtraContent.Google.ThoughtSignature
		}

		if tc.Function != nil {
			name = tc.Function.Name
			arguments = DecodeToolCallArguments(tc.Function.Arguments, name)
		}

		toolCall := ToolCall{
			ID:               tc.ID,
			Name:             name,
			Arguments:        arguments,
			ThoughtSignature: thoughtSignature,
		}

		if thoughtSignature != "" || tc.ExtraContent != nil {
			extraContent := &ExtraContent{
				ToolFeedbackExplanation: "",
			}
			if tc.ExtraContent != nil {
				extraContent.ToolFeedbackExplanation = tc.ExtraContent.ToolFeedbackExplanation
			}
			if thoughtSignature != "" {
				extraContent.Google = &GoogleExtra{
					ThoughtSignature: thoughtSignature,
				}
			}
			if extraContent.Google != nil || strings.TrimSpace(extraContent.ToolFeedbackExplanation) != "" {
				toolCall.ExtraContent = extraContent
			}
		}

		toolCalls = append(toolCalls, toolCall)
	}

	return &LLMResponse{
		Content:          choice.Message.Content,
		ReasoningContent: choice.Message.ReasoningContent,
		Reasoning:        choice.Message.Reasoning,
		ReasoningDetails: choice.Message.ReasoningDetails,
		ToolCalls:        toolCalls,
		FinishReason:     normalizeFinishReason(choice.FinishReason),
		Usage:            apiResponse.Usage.Info(),
	}, nil
}

// normalizeFinishReason normalizes finish_reason values across providers.
// Converts "length" to "truncated" for consistent handling.
func normalizeFinishReason(reason string) string {
	if reason == "length" {
		return "truncated"
	}
	return reason
}

// DecodeToolCallArguments decodes a tool call's arguments from raw JSON.
func DecodeToolCallArguments(raw json.RawMessage, name string) map[string]any {
	arguments := make(map[string]any)
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return arguments
	}

	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		log.Printf("common: failed to decode tool call arguments payload for %q: %v", name, err)
		arguments["raw"] = string(raw)
		return arguments
	}

	switch v := decoded.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return arguments
		}
		if err := json.Unmarshal([]byte(v), &arguments); err != nil {
			log.Printf("common: failed to decode tool call arguments for %q: %v", name, err)
			arguments["raw"] = v
		}
		return arguments
	case map[string]any:
		return v
	default:
		log.Printf("common: unsupported tool call arguments type for %q: %T", name, decoded)
		arguments["raw"] = string(raw)
		return arguments
	}
}

// --- HTTP response helpers ---

// HTTPError captures structured details for non-OK provider HTTP responses.
// Error preserves the previous user/log-facing text format for compatibility.
type HTTPError struct {
	StatusCode  int
	BodyPreview string
	ContentType string
	APIBase     string
	IsHTML      bool
}

func (e *HTTPError) Error() string {
	if e == nil {
		return "API request failed"
	}
	if e.IsHTML {
		return fmt.Sprintf(
			"API request failed: %s returned HTML instead of JSON (content-type: %s); check api_base or proxy configuration.\n  Status: %d\n  Body:   %s",
			e.APIBase,
			e.ContentType,
			e.StatusCode,
			e.BodyPreview,
		)
	}
	return fmt.Sprintf(
		"API request failed:\n  Status: %d\n  Body:   %s",
		e.StatusCode,
		e.BodyPreview,
	)
}

const (
	// errorBodyPreviewLen is large enough to keep a provider's JSON error
	// message intact (OpenRouter nests the upstream reason inside metadata.raw).
	errorBodyPreviewLen = 2048
	// errorBodyReadLimit reads past the preview so a longer body still shows "...".
	errorBodyReadLimit = errorBodyPreviewLen * 2
)

// HandleErrorResponse reads a non-200 response body and returns an appropriate error.
func HandleErrorResponse(resp *http.Response, apiBase string) error {
	contentType := resp.Header.Get("Content-Type")
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, errorBodyReadLimit))
	if readErr != nil {
		return fmt.Errorf("failed to read response: %w", readErr)
	}
	if LooksLikeHTML(body, contentType) {
		return WrapHTMLResponseError(resp.StatusCode, body, contentType, apiBase)
	}
	return &HTTPError{
		StatusCode:  resp.StatusCode,
		BodyPreview: ResponsePreview(body, errorBodyPreviewLen),
		ContentType: contentType,
		APIBase:     apiBase,
	}
}

// ReadAndParseResponse peeks at the response body to detect HTML errors,
// then parses the JSON response into an LLMResponse.
func ReadAndParseResponse(resp *http.Response, apiBase string) (*LLMResponse, error) {
	contentType := resp.Header.Get("Content-Type")
	reader := bufio.NewReader(resp.Body)
	prefix, err := reader.Peek(256)
	if err != nil && err != io.EOF && err != bufio.ErrBufferFull {
		return nil, fmt.Errorf("failed to inspect response: %w", err)
	}
	if LooksLikeHTML(prefix, contentType) {
		return nil, WrapHTMLResponseError(resp.StatusCode, prefix, contentType, apiBase)
	}
	out, err := ParseResponse(reader)
	if err != nil {
		return nil, fmt.Errorf("failed to parse JSON response: %w", err)
	}
	return out, nil
}

// LooksLikeHTML checks if the response body appears to be HTML.
func LooksLikeHTML(body []byte, contentType string) bool {
	contentType = strings.ToLower(strings.TrimSpace(contentType))
	if strings.Contains(contentType, "text/html") || strings.Contains(contentType, "application/xhtml+xml") {
		return true
	}
	prefix := bytes.ToLower(leadingTrimmedPrefix(body, 128))
	return bytes.HasPrefix(prefix, []byte("<!doctype html")) ||
		bytes.HasPrefix(prefix, []byte("<html")) ||
		bytes.HasPrefix(prefix, []byte("<head")) ||
		bytes.HasPrefix(prefix, []byte("<body"))
}

// WrapHTMLResponseError creates a descriptive error for HTML responses.
func WrapHTMLResponseError(statusCode int, body []byte, contentType, apiBase string) error {
	return &HTTPError{
		StatusCode:  statusCode,
		BodyPreview: ResponsePreview(body, 128),
		ContentType: contentType,
		APIBase:     apiBase,
		IsHTML:      true,
	}
}

// ResponsePreview returns a truncated preview of a response body for error
// messages. Provider bodies are untrusted and sometimes echo request
// credentials, so they are masked before truncation: previewing first would
// leave a partial secret at the cut.
func ResponsePreview(body []byte, maxLen int) string {
	trimmed := redact.Text(string(bytes.TrimSpace(body)))
	if trimmed == "" {
		return "<empty>"
	}
	if len(trimmed) <= maxLen {
		return trimmed
	}
	return trimmed[:maxLen] + "..."
}

func leadingTrimmedPrefix(body []byte, maxLen int) []byte {
	i := 0
	for i < len(body) {
		switch body[i] {
		case ' ', '\t', '\n', '\r', '\f', '\v':
			i++
		default:
			end := i + maxLen
			if end > len(body) {
				end = len(body)
			}
			return body[i:end]
		}
	}
	return nil
}

// --- Numeric helpers ---

// AsInt converts various numeric types to int.
func AsInt(v any) (int, bool) {
	switch val := v.(type) {
	case int:
		return val, true
	case int64:
		return int(val), true
	case float64:
		return int(val), true
	case float32:
		return int(val), true
	default:
		return 0, false
	}
}

// NewStreamingJSONReader serializes v as JSON into an io.Pipe and returns the
// read end, for use as an HTTP request body.
//
// json.Marshal builds the full JSON in a pooled encode buffer and then returns
// a second, exact-size copy of it, which the old bytes.NewReader body kept alive
// for the whole request. For vision requests that is tens of megabytes of base64
// image data on top of what the message structs already hold.
//
// json.Encoder.Encode skips that second copy, but it is not incremental: it
// still encodes the whole value into its internal buffer and hands it to the
// pipe in a single Write, which returns only once the HTTP transport has read
// it all. The saving is therefore one payload-sized copy (the peak while
// marshaling), not a body that is never fully materialized.
//
// The HTTP transport closes the returned reader once the request is sent, which
// unblocks the producer goroutine if it is still writing.
//
// Unlike json.Marshal, Encode terminates the value with a newline, so the body
// is one byte longer. It is insignificant whitespace to any JSON parser.
//
// An encoding error is delivered to the reader as a read error, wrapped with
// "serializing request body" since it no longer surfaces before the request is
// sent the way a json.Marshal error did.
func NewStreamingJSONReader(v any) io.ReadCloser {
	pr, pw := io.Pipe()
	go func() {
		err := json.NewEncoder(pw).Encode(v)
		if err != nil {
			err = fmt.Errorf("serializing request body: %w", err)
		}
		_ = pw.CloseWithError(err)
	}()
	return pr
}

// JSONRequestOption configures NewJSONRequest.
type JSONRequestOption func(*jsonRequestOptions)

type jsonRequestOptions struct {
	streamLargeStrings bool
}

// WithStreamedStrings lets NewJSONRequest write large escape-free strings
// straight from v instead of copying them into the encoder buffer, giving the
// body an exact Content-Length. v must not be mutated while the request is in
// flight. Without this option the request keeps the chunked pipe body.
func WithStreamedStrings() JSONRequestOption {
	return func(o *jsonRequestOptions) { o.streamLargeStrings = true }
}

// NewJSONRequest builds a request whose body is v encoded as JSON.
//
// By default the body is NewStreamingJSONReader's pipe: it has no known length,
// so the request goes out with chunked transfer encoding. GetBody restores the
// body for retries on a stale keep-alive connection and 307/308 redirects by
// re-encoding v; v must not be mutated while the request is in flight.
//
// With WithStreamedStrings, large escape-free strings and streamed media files
// are written from where they already live and the request carries an exact
// Content-Length, which also suits gateways that reject chunked uploads. A
// streamed file captures its size when its ref is serialized, so a replay
// reopens it for the same bytes and keeps that length even if the file changed.
//
// If the request cannot be built, the body is closed so the encoder goroutine
// does not stay blocked on a pipe nobody will ever read.
func NewJSONRequest(
	ctx context.Context,
	method, endpoint string,
	v any,
	opts ...JSONRequestOption,
) (*http.Request, error) {
	var config jsonRequestOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&config)
		}
	}
	bodyFor := func() (io.ReadCloser, int64) {
		if config.streamLargeStrings {
			return jsonBody(v)
		}
		return NewStreamingJSONReader(v), -1
	}
	body, length := bodyFor()
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		_ = body.Close()
		return nil, err
	}
	if length >= 0 {
		req.ContentLength = length
	}
	req.GetBody = func() (io.ReadCloser, error) {
		replay, replayLength := bodyFor()
		if config.streamLargeStrings {
			if replayLength >= 0 {
				req.ContentLength = replayLength
			} else {
				req.ContentLength = 0 // unknown length: the transport chunks it
			}
		}
		return replay, nil
	}
	return req, nil
}

// AsFloat converts various numeric types to float64.
func AsFloat(v any) (float64, bool) {
	switch val := v.(type) {
	case float64:
		return val, true
	case float32:
		return float64(val), true
	case int:
		return float64(val), true
	case int64:
		return float64(val), true
	default:
		return 0, false
	}
}
