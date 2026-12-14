// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package anthropicmessages

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sipeed/picoclaw/pkg/providers/common"
	"github.com/sipeed/picoclaw/pkg/providers/protocoltypes"
	"github.com/sipeed/picoclaw/pkg/redact"
)

type (
	ToolCall               = protocoltypes.ToolCall
	FunctionCall           = protocoltypes.FunctionCall
	LLMResponse            = protocoltypes.LLMResponse
	UsageInfo              = protocoltypes.UsageInfo
	Message                = protocoltypes.Message
	ToolDefinition         = protocoltypes.ToolDefinition
	ToolFunctionDefinition = protocoltypes.ToolFunctionDefinition
)

const (
	defaultAPIVersion     = "2023-06-01"
	defaultBaseURL        = "https://api.anthropic.com/v1"
	defaultRequestTimeout = 120 * time.Second

	// anthropicOAuthBetaHeader is required by Claude subscription tokens.
	anthropicOAuthBetaHeader = "oauth-2025-04-20"

	// maxCacheBreakpoints is the number of cache_control blocks the API
	// accepts per request.
	maxCacheBreakpoints = 4

	// maxSystemCacheBreakpoints reserves the other slots for the stable tool
	// array and the rolling conversation tail. The context builder normally
	// emits a single static-prefix marker; the cap protects against future
	// callers adding one marker per volatile system block.
	maxSystemCacheBreakpoints = 2

	streamingReadIdleTimeout = 5 * time.Minute
)

// Provider implements Anthropic Messages API via HTTP (without SDK).
// It supports custom endpoints that use Anthropic's native message format.
type Provider struct {
	apiKey        string
	apiBase       string
	httpClient    *http.Client
	userAgent     string
	proxy         string
	customHeaders map[string]string
	session       common.SessionHeader
	tokenSource   func() (string, error)
}

// Option customizes a Provider built with NewProviderWithOptions.
type Option func(*Provider)

// WithProxy routes requests through the given proxy URL.
func WithProxy(proxy string) Option {
	return func(p *Provider) { p.proxy = proxy }
}

// WithCustomHeaders adds static headers to every request.
func WithCustomHeaders(headers map[string]string) Option {
	return func(p *Provider) { p.customHeaders = headers }
}

// WithSessionHeader makes every request carry options["session_key"] (or
// fallback when absent) in the named header; an explicit custom header wins.
func WithSessionHeader(name, fallback string) Option {
	return func(p *Provider) {
		p.session = common.SessionHeader{Name: strings.TrimSpace(name), Fallback: fallback}
	}
}

// SetSessionHeader makes every request carry options["session_key"] (or
// fallback when absent) in the named header. It implements the generic
// session-header setter used by the provider factory, so a configured
// session_header overrides the default used by OpenCode Go routes.
func (p *Provider) SetSessionHeader(name, fallback string) {
	p.session = common.SessionHeader{Name: strings.TrimSpace(name), Fallback: fallback}
}

// WithTokenSource makes the provider resolve and refresh its OAuth access
// token on every request. Claude subscription tokens require Bearer auth, the
// oauth beta header, and streaming responses.
func WithTokenSource(tokenSource func() (string, error)) Option {
	return func(p *Provider) { p.tokenSource = tokenSource }
}

// SupportsThinking implements providers.ThinkingCapable.
func (p *Provider) SupportsThinking() bool { return true }

// NewProvider creates a new Anthropic Messages API provider.
func NewProvider(apiKey, apiBase, userAgent string) *Provider {
	return NewProviderWithTimeout(apiKey, apiBase, userAgent, 0)
}

// NewProviderWithTimeout creates a provider with custom request timeout.
func NewProviderWithTimeout(apiKey, apiBase, userAgent string, timeoutSeconds int) *Provider {
	return NewProviderWithOptions(apiKey, apiBase, userAgent, timeoutSeconds)
}

// NewProviderWithOptions creates a provider with a custom request timeout plus
// optional proxy, custom headers and session header.
func NewProviderWithOptions(
	apiKey, apiBase, userAgent string,
	timeoutSeconds int,
	opts ...Option,
) *Provider {
	p := &Provider{
		apiKey:    apiKey,
		apiBase:   common.NormalizeBaseURL(apiBase, defaultBaseURL, true),
		userAgent: userAgent,
	}
	for _, opt := range opts {
		opt(p)
	}
	p.httpClient = common.NewHTTPClient(p.proxy)
	p.httpClient.Timeout = defaultRequestTimeout
	if timeoutSeconds > 0 {
		p.httpClient.Timeout = time.Duration(timeoutSeconds) * time.Second
	}
	return p
}

// Chat sends messages to the Anthropic Messages API and returns the response.
func (p *Provider) Chat(
	ctx context.Context,
	messages []Message,
	tools []ToolDefinition,
	model string,
	options map[string]any,
) (*LLMResponse, error) {
	oauth := p.tokenSource != nil
	apiKey := p.apiKey
	if oauth {
		token, err := p.tokenSource()
		if err != nil {
			return nil, fmt.Errorf("refreshing token: %w", err)
		}
		apiKey = token
	}
	if strings.TrimSpace(apiKey) == "" {
		return nil, fmt.Errorf("API key not configured")
	}

	// Build request body
	requestBody, err := buildRequestBody(messages, tools, model, options)
	if err != nil {
		return nil, fmt.Errorf("building request body: %w", err)
	}
	if oauth {
		// Claude subscription tokens are only accepted on the streaming path.
		requestBody["stream"] = true
	}

	// Build request URL
	endpointURL, err := url.JoinPath(p.apiBase, "messages")
	if err != nil {
		return nil, fmt.Errorf("building endpoint URL: %w", err)
	}

	// Create HTTP request, streaming the JSON body so the request is not
	// materialized a second time in memory.
	req, err := common.NewJSONRequest(ctx, "POST", endpointURL, requestBody)
	if err != nil {
		return nil, fmt.Errorf("creating HTTP request: %w", err)
	}

	// Set headers
	req.Header.Set("Content-Type", "application/json")
	if oauth {
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.Header.Set("Anthropic-Beta", anthropicOAuthBetaHeader)
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("X-Api-Key", apiKey)
	}
	req.Header.Set("Anthropic-Version", defaultAPIVersion)
	if p.userAgent != "" {
		req.Header.Set("User-Agent", p.userAgent)
	}
	for k, v := range p.customHeaders {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}
	p.session.Apply(req.Header, options)

	// Streaming responses can outlive the regular request timeout.
	client := p.httpClient
	if oauth {
		client = &http.Client{Transport: p.httpClient.Transport}
	}

	// Execute request
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("executing HTTP request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		return nil, httpStatusError(resp.StatusCode, body)
	}

	if oauth {
		return parseStreamResponse(
			ctx,
			common.WithStreamingReadIdleTimeout(resp.Body, streamingReadIdleTimeout),
		)
	}

	// Read response body
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading response body: %w", err)
	}

	return parseResponseBody(body)
}

// httpStatusError formats a provider HTTP failure. Gateway bodies sometimes
// echo request credentials, so they are redacted before being embedded.
func httpStatusError(statusCode int, body []byte) error {
	bodyText := redact.Text(string(body))
	switch statusCode {
	case http.StatusUnauthorized:
		return fmt.Errorf("authentication failed (401): check your API key or OAuth token")
	case http.StatusTooManyRequests:
		return fmt.Errorf("rate limited (429): %s", bodyText)
	case http.StatusBadRequest:
		return fmt.Errorf("bad request (400): %s", bodyText)
	case http.StatusNotFound:
		return fmt.Errorf("endpoint not found (404): %s", bodyText)
	case http.StatusInternalServerError:
		return fmt.Errorf("internal server error (500): %s", bodyText)
	case http.StatusServiceUnavailable:
		return fmt.Errorf("service unavailable (503): %s", bodyText)
	default:
		return fmt.Errorf("API request failed with status %d: %s", statusCode, bodyText)
	}
}

// GetDefaultModel returns the default model for this provider.
func (p *Provider) GetDefaultModel() string {
	return "claude-sonnet-4.6"
}

// ReplaysReasoningContent reports that this provider never sends the stored
// ReasoningContent string back; its request builder only emits text and
// tool_use blocks.
func (p *Provider) ReplaysReasoningContent() bool { return false }

// buildRequestBody converts internal message format to Anthropic Messages API format.
func buildRequestBody(
	messages []Message,
	tools []ToolDefinition,
	model string,
	options map[string]any,
) (map[string]any, error) {
	// max_tokens is required and guaranteed by agent loop
	maxTokens, ok := common.AsInt(options["max_tokens"])
	if !ok {
		return nil, fmt.Errorf("max_tokens is required in options")
	}

	model = normalizeModelID(model)

	result := map[string]any{
		"model":      model,
		"max_tokens": int64(maxTokens),
		"messages":   []any{},
	}

	// Set temperature from options, except for models that reject it.
	if temp, ok := common.AsFloat(options["temperature"]); ok &&
		!common.ModelDeprecatesTemperature(model) {
		result["temperature"] = temp
	}

	cachingSupported := supportsAutomaticPromptCaching(model)

	// Process messages
	var systemPrompt string
	var systemParts []any
	breakpoints := 0
	var apiMessages []any

	for _, msg := range messages {
		switch msg.Role {
		case "system":
			// Prefer structured SystemParts for per-block cache_control.
			// This enables LLM-side KV cache reuse: the static block's prefix
			// hash stays stable across requests while dynamic parts change freely.
			// Non-Claude endpoints may reject cache_control, so keep using the
			// plain system string there.
			if len(msg.SystemParts) > 0 && cachingSupported {
				// Flush any plain system text accumulated before the first
				// structured message so block order is preserved.
				if systemPrompt != "" {
					systemParts = append(
						systemParts,
						map[string]any{"type": "text", "text": systemPrompt},
					)
					systemPrompt = ""
				}
				for _, part := range msg.SystemParts {
					block := map[string]any{"type": "text", "text": part.Text}
					if part.CacheControl != nil && part.CacheControl.Type == "ephemeral" &&
						breakpoints < maxSystemCacheBreakpoints {
						block["cache_control"] = map[string]any{"type": "ephemeral"}
						breakpoints++
					}
					systemParts = append(systemParts, block)
				}
				continue
			}

			// Accumulate plain system messages as the fallback string, or as
			// an ordered block after structured parts have started.
			content := msg.Content
			if content == "" && len(msg.SystemParts) > 0 {
				var joined strings.Builder
				for _, part := range msg.SystemParts {
					joined.WriteString(part.Text)
				}
				content = joined.String()
			}
			if content == "" {
				continue
			}
			if len(systemParts) > 0 {
				systemParts = append(systemParts, map[string]any{"type": "text", "text": content})
				continue
			}
			if systemPrompt != "" {
				systemPrompt += "\n\n" + content
			} else {
				systemPrompt = content
			}

		case "user":
			if msg.ToolCallID != "" {
				// Tool result message — merge into previous user message if it contains tool_results
				toolResultBlock := map[string]any{
					"type":        "tool_result",
					"tool_use_id": msg.ToolCallID,
					"content":     msg.Content,
				}
				if len(apiMessages) > 0 {
					if prev, ok := apiMessages[len(apiMessages)-1].(map[string]any); ok &&
						prev["role"] == "user" {
						if content, ok := prev["content"].([]map[string]any); ok {
							prev["content"] = append(content, toolResultBlock)
							continue
						}
					}
				}
				apiMessages = append(apiMessages, map[string]any{
					"role":    "user",
					"content": []map[string]any{toolResultBlock},
				})
			} else {
				// Regular user message
				apiMessages = append(apiMessages, map[string]any{
					"role":    "user",
					"content": msg.Content,
				})
			}

		case "assistant":
			content := []any{}

			// Add text content if present
			if msg.Content != "" {
				content = append(content, map[string]any{
					"type": "text",
					"text": msg.Content,
				})
			}

			// Add tool_use blocks
			for _, tc := range msg.ToolCalls {
				// Resolve tool name: prefer tc.Name, fallback to tc.Function.Name
				// (tc.Name/tc.Arguments are json:"-" and may be empty when
				// history is reloaded from the session store)
				toolName := tc.Name
				if toolName == "" && tc.Function != nil {
					toolName = tc.Function.Name
				}
				if strings.TrimSpace(toolName) == "" {
					continue
				}

				// Resolve arguments: prefer tc.Arguments, fallback to parsing
				// tc.Function.Arguments
				input := tc.Arguments
				if input == nil && tc.Function != nil && tc.Function.Arguments != "" {
					if err := json.Unmarshal([]byte(tc.Function.Arguments), &input); err != nil {
						input = map[string]any{}
					}
				}
				// Handle nil Arguments (GLM-4 may return null input)
				if input == nil {
					input = map[string]any{}
				}

				toolUse := map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  toolName,
					"input": input,
				}
				content = append(content, toolUse)
			}

			apiMessages = append(apiMessages, map[string]any{
				"role":    "assistant",
				"content": content,
			})

		case "tool":
			// Tool result (alternative format) — merge into previous user message if it contains tool_results
			toolResultBlock := map[string]any{
				"type":        "tool_result",
				"tool_use_id": msg.ToolCallID,
				"content":     msg.Content,
			}
			if len(apiMessages) > 0 {
				if prev, ok := apiMessages[len(apiMessages)-1].(map[string]any); ok &&
					prev["role"] == "user" {
					if content, ok := prev["content"].([]map[string]any); ok {
						prev["content"] = append(content, toolResultBlock)
						continue
					}
				}
			}
			apiMessages = append(apiMessages, map[string]any{
				"role":    "user",
				"content": []map[string]any{toolResultBlock},
			})
		}
	}

	result["messages"] = apiMessages

	// Structured system parts carry their own cache breakpoints. Fall back to
	// the plain string when the caller did not provide them.
	explicitSystem := len(systemParts) > 0
	if explicitSystem {
		result["system"] = systemParts
	} else if systemPrompt != "" {
		result["system"] = systemPrompt
	}

	// Add tools if present. The stable tool array gets a reserved breakpoint:
	// tools precede the system prompt in Anthropic's cache hierarchy, so
	// marking the last one keeps the whole array cached even when the volatile
	// system suffix or the conversation changes later in the request.
	if len(tools) > 0 {
		cacheLast := cachingSupported && breakpoints < maxCacheBreakpoints
		result["tools"] = buildTools(tools, cacheLast)
		if cacheLast {
			breakpoints++
		}
	}

	// Explicit layout: the static system prefix and/or the stable tool array
	// already carry markers, so the remaining slots go to the newest completed
	// conversation endpoints. This gives the native Anthropic path a moving
	// cache tail even when SystemParts suppress top-level automatic caching.
	useExplicitLayout := cachingSupported && (explicitSystem || len(tools) > 0)
	if useExplicitLayout {
		if remaining := maxCacheBreakpoints - breakpoints; remaining > 0 {
			breakpoints += markMessageCacheBreakpoints(
				apiMessages,
				map[string]any{"type": "ephemeral"},
				remaining,
			)
		}
	} else if cachingSupported {
		// No explicit sections: let Anthropic place and advance one automatic
		// breakpoint on the last cacheable block.
		result["cache_control"] = map[string]any{"type": "ephemeral"}
	}

	// Extended Thinking / Adaptive Thinking.
	if level, ok := options["thinking_level"].(string); ok && level != "" && level != "off" {
		applyThinkingConfig(result, int64(maxTokens), level)
	}

	return result, nil
}

// normalizeModelID maps the dotted version spelling used in config files
// (claude-sonnet-4.6) to the hyphenated model ID required by the API.
func normalizeModelID(model string) string {
	model = strings.TrimSpace(model)
	if strings.Contains(strings.ToLower(model), "claude") {
		return strings.ReplaceAll(model, ".", "-")
	}
	return model
}

// supportsAutomaticPromptCaching reports whether the model belongs to the
// Anthropic Claude family, which accepts the top-level cache_control field
// used for automatic prompt caching. Non-Claude models served through
// Anthropic-compatible endpoints may not understand the field.
func supportsAutomaticPromptCaching(model string) bool {
	return strings.Contains(strings.ToLower(strings.TrimSpace(model)), "claude")
}

// buildTools converts tool definitions to Anthropic format.
func buildTools(tools []ToolDefinition, cacheLast bool) []any {
	result := make([]any, len(tools))
	for i, tool := range tools {
		toolDef := map[string]any{
			"name":         tool.Function.Name,
			"description":  tool.Function.Description,
			"input_schema": tool.Function.Parameters,
		}
		if cacheLast && i == len(tools)-1 {
			toolDef["cache_control"] = map[string]any{"type": "ephemeral"}
		}
		result[i] = toolDef
	}
	return result
}

// applyThinkingConfig sets thinking parameters based on the level value.
// "adaptive" uses the adaptive thinking API (Claude 4.6+).
// All other levels use budget_tokens which is universally supported.
//
// Anthropic API constraint: temperature must not be set when thinking is
// enabled, and budget_tokens must be strictly less than max_tokens.
func applyThinkingConfig(request map[string]any, maxTokens int64, level string) {
	// Anthropic API rejects requests with temperature set alongside thinking.
	delete(request, "temperature")

	if level == "adaptive" {
		request["thinking"] = map[string]any{
			"type":    "adaptive",
			"display": "summarized",
		}
		request["output_config"] = map[string]any{"effort": "high"}
		return
	}

	budget := int64(levelToBudget(level))
	if budget <= 0 || maxTokens <= 1 {
		return
	}

	// budget_tokens must be < max_tokens; clamp to respect the user setting.
	if budget >= maxTokens {
		log.Printf(
			"anthropic: budget_tokens (%d) clamped to %d (max_tokens-1)",
			budget,
			maxTokens-1,
		)
		budget = maxTokens - 1
	} else if budget > maxTokens*80/100 {
		log.Printf("anthropic: thinking budget (%d) exceeds 80%% of max_tokens (%d), output may be truncated",
			budget, maxTokens)
	}
	request["thinking"] = map[string]any{
		"type":          "enabled",
		"budget_tokens": budget,
	}
}

// levelToBudget maps a thinking level to budget_tokens.
// Values are based on Anthropic's recommendations and community best practices:
//
//	low    =  4,096  — simple reasoning, quick debugging (Claude Code "think")
//	medium = 16,384  — Anthropic recommended sweet spot for most tasks
//	high   = 32,000  — complex architecture, deep analysis (diminishing returns above this)
//	xhigh  = 64,000  — extreme reasoning, research problems, benchmarks
//
// Note: For Claude 4.6+, prefer adaptive thinking over manual budget_tokens.
func levelToBudget(level string) int {
	switch level {
	case "low":
		return 4096
	case "medium":
		return 16384
	case "high":
		return 32000
	case "xhigh":
		return 64000
	default:
		return 0
	}
}

// parseResponseBody parses Anthropic Messages API response.
func parseResponseBody(body []byte) (*LLMResponse, error) {
	var resp anthropicMessageResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("parsing JSON response: %w", err)
	}

	// Extract content and tool calls
	var content, reasoning strings.Builder
	toolCalls := make(
		[]ToolCall,
		0,
	) // Initialize as empty slice (not nil) for consistent JSON serialization

	for _, block := range resp.Content {
		switch block.Type {
		case "thinking":
			reasoning.WriteString(block.Thinking)
		case "text":
			content.WriteString(block.Text)
		case "tool_use":
			argsJSON, _ := json.Marshal(block.Input)
			toolCalls = append(toolCalls, ToolCall{
				ID:        block.ID,
				Name:      block.Name,
				Arguments: block.Input,
				Function: &FunctionCall{
					Name:      block.Name,
					Arguments: string(argsJSON),
				},
			})
		}
	}

	return buildLLMResponse(
		content.String(),
		reasoning.String(),
		toolCalls,
		resp.StopReason,
		resp.Usage,
	), nil
}

// parseStreamResponse consumes an Anthropic Messages SSE stream. Claude
// subscription tokens only accept streaming requests, so this path mirrors
// the non-streaming response parser while accumulating incremental deltas.
func parseStreamResponse(ctx context.Context, body io.Reader) (*LLMResponse, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), 10*1024*1024)

	var content, reasoning strings.Builder
	toolAccums := map[int]*anthropicToolAccum{}
	var toolOrder []int
	var usage usageInfo
	stopReason := ""
	done := false

	var data strings.Builder
	processEvent := func() error {
		raw := strings.TrimSpace(data.String())
		data.Reset()
		if raw == "" {
			return nil
		}

		var event anthropicStreamEvent
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			return fmt.Errorf("parsing stream event: %w", err)
		}

		switch event.Type {
		case "message_start":
			if event.Message != nil {
				usage = event.Message.Usage
			}
		case "content_block_start":
			if event.ContentBlock != nil && event.ContentBlock.Type == "tool_use" {
				toolAccums[event.Index] = &anthropicToolAccum{
					id:   event.ContentBlock.ID,
					name: event.ContentBlock.Name,
				}
				toolOrder = append(toolOrder, event.Index)
			}
		case "content_block_delta":
			if event.Delta == nil {
				return nil
			}
			switch event.Delta.Type {
			case "text_delta":
				content.WriteString(event.Delta.Text)
			case "thinking_delta":
				reasoning.WriteString(event.Delta.Thinking)
			case "input_json_delta":
				if acc := toolAccums[event.Index]; acc != nil {
					acc.argsJSON.WriteString(event.Delta.PartialJSON)
				}
			}
		case "message_delta":
			if event.Delta != nil && event.Delta.StopReason != "" {
				stopReason = event.Delta.StopReason
			}
			if event.Usage != nil {
				mergeStreamUsage(&usage, event.Usage)
			}
		case "message_stop":
			done = true
		case "error":
			message := "unknown error"
			if event.Error != nil && event.Error.Message != "" {
				message = event.Error.Message
			}
			return fmt.Errorf("claude API stream error: %s", message)
		}
		return nil
	}

	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line := strings.TrimSuffix(scanner.Text(), "\r")
		if line == "" {
			if err := processEvent(); err != nil {
				return nil, err
			}
			if done {
				break
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			chunk := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(chunk)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading stream: %w", err)
	}
	if data.Len() > 0 {
		if err := processEvent(); err != nil {
			return nil, err
		}
	}
	if !done && content.Len() == 0 && reasoning.Len() == 0 && len(toolAccums) == 0 {
		return nil, fmt.Errorf("claude API stream ended without a response")
	}

	toolCalls := make([]ToolCall, 0, len(toolOrder))
	for _, index := range toolOrder {
		acc := toolAccums[index]
		if acc == nil || strings.TrimSpace(acc.name) == "" {
			continue
		}
		args := map[string]any{}
		if raw := strings.TrimSpace(acc.argsJSON.String()); raw != "" {
			if err := json.Unmarshal([]byte(raw), &args); err != nil {
				log.Printf(
					"anthropic: failed to decode streamed tool call input for %q: %v",
					acc.name,
					err,
				)
				args = map[string]any{"raw": raw}
			}
		}
		argsJSON, _ := json.Marshal(args)
		toolCalls = append(toolCalls, ToolCall{
			ID:        acc.id,
			Name:      acc.name,
			Arguments: args,
			Function: &FunctionCall{
				Name:      acc.name,
				Arguments: string(argsJSON),
			},
		})
	}

	return buildLLMResponse(content.String(), reasoning.String(), toolCalls, stopReason, usage), nil
}

// mergeStreamUsage folds cumulative usage from a message_delta event into the
// values captured at message_start. Anthropic only sends the output count on
// the delta event, but proxies sometimes repeat every counter.
func mergeStreamUsage(dst *usageInfo, src *usageInfo) {
	if src.InputTokens > 0 {
		dst.InputTokens = src.InputTokens
	}
	if src.OutputTokens > 0 {
		dst.OutputTokens = src.OutputTokens
	}
	if src.CacheReadInputTokens > 0 {
		dst.CacheReadInputTokens = src.CacheReadInputTokens
	}
	if src.CacheCreationInputTokens > 0 {
		dst.CacheCreationInputTokens = src.CacheCreationInputTokens
	}
}

func buildLLMResponse(
	content string,
	reasoning string,
	toolCalls []ToolCall,
	stopReason string,
	usage usageInfo,
) *LLMResponse {
	finishReason := "stop"
	switch stopReason {
	case "tool_use":
		finishReason = "tool_calls"
	case "max_tokens":
		finishReason = "length"
	}

	return &LLMResponse{
		Content:      content,
		Reasoning:    reasoning,
		ToolCalls:    toolCalls,
		FinishReason: finishReason,
		Usage:        usage.Info(),
	}
}

// Anthropic API response structures

type anthropicMessageResponse struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	Role       string         `json:"role"`
	Content    []contentBlock `json:"content"`
	StopReason string         `json:"stop_reason"`
	Model      string         `json:"model"`
	Usage      usageInfo      `json:"usage"`
}

type contentBlock struct {
	Type     string         `json:"type"`
	Text     string         `json:"text,omitempty"`
	Thinking string         `json:"thinking,omitempty"`
	ID       string         `json:"id,omitempty"`
	Name     string         `json:"name,omitempty"`
	Input    map[string]any `json:"input,omitempty"`
}

type usageInfo struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
}

// Info converts the Anthropic wire counters to the canonical shape. Anthropic
// excludes cache reads and writes from input_tokens; fold them into the prompt
// count to match the OpenAI semantics used elsewhere, while keeping the split.
func (u usageInfo) Info() *UsageInfo {
	cacheRead := int(u.CacheReadInputTokens)
	cacheCreation := int(u.CacheCreationInputTokens)
	promptTokens := int(u.InputTokens) + cacheRead + cacheCreation
	return &UsageInfo{
		PromptTokens:        promptTokens,
		CompletionTokens:    int(u.OutputTokens),
		TotalTokens:         promptTokens + int(u.OutputTokens),
		CacheReadTokens:     cacheRead,
		CacheCreationTokens: cacheCreation,
	}
}

// anthropicStreamEvent is the subset of a Messages SSE event used by the
// streaming parser.
type anthropicStreamEvent struct {
	Type         string          `json:"type"`
	Index        int             `json:"index"`
	Message      *streamMessage  `json:"message"`
	ContentBlock *contentBlock   `json:"content_block"`
	Delta        *streamDelta    `json:"delta"`
	Usage        *usageInfo      `json:"usage"`
	Error        *streamAPIError `json:"error"`
}

type streamMessage struct {
	Usage usageInfo `json:"usage"`
}

type streamDelta struct {
	Type        string `json:"type"`
	Text        string `json:"text"`
	Thinking    string `json:"thinking"`
	PartialJSON string `json:"partial_json"`
	StopReason  string `json:"stop_reason"`
}

type streamAPIError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type anthropicToolAccum struct {
	id       string
	name     string
	argsJSON strings.Builder
}

// markMessageCacheBreakpoints places cache_control on the newest completed
// conversation endpoints. The provider receives tool results as user messages
// containing tool_result blocks, so endpoint detection works on content blocks
// rather than on the OpenAI-style role:tool wire shape.
func markMessageCacheBreakpoints(messages []any, marker map[string]any, maxMarkers int) int {
	if maxMarkers <= 0 || len(messages) == 0 {
		return 0
	}
	endpoints := completedMessageEndpoints(messages)
	if len(endpoints) > maxMarkers {
		endpoints = endpoints[len(endpoints)-maxMarkers:]
	}
	marked := 0
	for _, index := range endpoints {
		if markMessageCacheBreakpoint(messages[index], marker) {
			marked++
		}
	}
	return marked
}

// completedMessageEndpoints returns, in ascending order, the indexes of
// messages that close a complete turn or tool run. A user message followed by
// more history is the start of a turn, not its end; incomplete assistant turns
// (empty content with no tool results) are skipped so the marker never lands on
// a block Anthropic considers open.
func completedMessageEndpoints(messages []any) []int {
	endpoints := make([]int, 0, len(messages))
	for i := 0; i < len(messages); i++ {
		msg, ok := messages[i].(map[string]any)
		if !ok {
			continue
		}
		role, _ := msg["role"].(string)
		switch role {
		case "assistant":
			if messageHasToolUse(msg) {
				if i+1 < len(messages) && messageHasToolResult(messages[i+1]) {
					endpoints = append(endpoints, i+1)
					i++
				}
				continue
			}
			if contentHasNonEmptyText(msg["content"]) {
				endpoints = append(endpoints, i)
			}
		case "user":
			if messageHasToolResult(msg) {
				// Normally consumed by the preceding assistant tool_use
				// branch. An orphan tool result is not a safe breakpoint.
				continue
			}
			if i == len(messages)-1 && contentHasNonEmptyText(msg["content"]) {
				endpoints = append(endpoints, i)
			}
		}
	}
	return endpoints
}

func messageHasToolUse(msg map[string]any) bool {
	return contentHasBlockType(msg["content"], "tool_use")
}

func messageHasToolResult(message any) bool {
	msg, ok := message.(map[string]any)
	return ok && contentHasBlockType(msg["content"], "tool_result")
}

func contentHasBlockType(content any, blockType string) bool {
	var blocks []any
	switch typed := content.(type) {
	case []any:
		blocks = typed
	case []map[string]any:
		blocks = make([]any, len(typed))
		for i := range typed {
			blocks[i] = typed[i]
		}
	default:
		return false
	}
	for _, block := range blocks {
		blockMap, ok := block.(map[string]any)
		if ok && blockMap["type"] == blockType {
			return true
		}
	}
	return false
}

func contentHasNonEmptyText(content any) bool {
	switch typed := content.(type) {
	case string:
		return strings.TrimSpace(typed) != ""
	case []any:
		for _, block := range typed {
			blockMap, ok := block.(map[string]any)
			if ok && blockMap["type"] == "text" {
				if text, _ := blockMap["text"].(string); strings.TrimSpace(text) != "" {
					return true
				}
			}
		}
	case []map[string]any:
		for _, block := range typed {
			if block["type"] == "text" {
				if text, _ := block["text"].(string); strings.TrimSpace(text) != "" {
					return true
				}
			}
		}
	}
	return false
}

func markMessageCacheBreakpoint(message any, marker map[string]any) bool {
	msg, ok := message.(map[string]any)
	if !ok {
		return false
	}
	switch content := msg["content"].(type) {
	case string:
		if strings.TrimSpace(content) == "" {
			return false
		}
		msg["content"] = []any{map[string]any{
			"type": "text", "text": content, "cache_control": marker,
		}}
		return true
	case []any:
		if len(content) == 0 {
			return false
		}
		last, ok := content[len(content)-1].(map[string]any)
		if !ok {
			return false
		}
		if _, exists := last["cache_control"]; exists {
			return false
		}
		last["cache_control"] = marker
		return true
	case []map[string]any:
		if len(content) == 0 {
			return false
		}
		last := content[len(content)-1]
		if _, exists := last["cache_control"]; exists {
			return false
		}
		last["cache_control"] = marker
		return true
	default:
		return false
	}
}
