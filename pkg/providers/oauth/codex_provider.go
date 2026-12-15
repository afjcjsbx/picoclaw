package oauthprovider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/auth"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers/common"
	orc "github.com/afjcjsbx/picoclaw/pkg/providers/openai_responses_common"
)

const (
	codexDefaultModel      = "gpt-5.3-codex"
	codexDefaultBaseURL    = "https://chatgpt.com/backend-api/codex"
	codexStreamIdleTimeout = 5 * time.Minute
)

type CodexProvider struct {
	apiKey          string
	baseURL         string
	accountID       string
	tokenSource     func() (string, string, error)
	enableWebSearch bool
	httpClient      *http.Client
}

const defaultCodexInstructions = "You are Codex, a coding assistant."

// CodexAPIError captures the error payload returned by the Codex backend.
type CodexAPIError struct {
	StatusCode int
	Type       string
	Code       string
	Param      string
	Message    string
	RequestID  string
}

func (e *CodexAPIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("codex API returned status %d", e.StatusCode)
	}
	return e.Message
}

func NewCodexProvider(token, accountID string) *CodexProvider {
	client := common.NewHTTPClient("")
	// Streaming responses can outlive the default non-streaming timeout.
	client.Timeout = 0
	return &CodexProvider{
		apiKey:          token,
		baseURL:         codexDefaultBaseURL,
		accountID:       accountID,
		enableWebSearch: true,
		httpClient:      client,
	}
}

func NewCodexProviderWithTokenSource(
	token, accountID string, tokenSource func() (string, string, error),
) *CodexProvider {
	p := NewCodexProvider(token, accountID)
	p.tokenSource = tokenSource
	return p
}

func (p *CodexProvider) Chat(
	ctx context.Context, messages []Message, tools []ToolDefinition, model string, options map[string]any,
) (*LLMResponse, error) {
	accountID := p.accountID
	resolvedModel, fallbackReason := resolveCodexModel(model)
	if fallbackReason != "" {
		logger.WarnCF(
			"provider.codex",
			"Requested model is not compatible with Codex backend, using fallback",
			map[string]any{
				"requested_model": model,
				"resolved_model":  resolvedModel,
				"reason":          fallbackReason,
			},
		)
	}

	token := p.apiKey
	if p.tokenSource != nil {
		tok, accID, err := p.tokenSource()
		if err != nil {
			return nil, fmt.Errorf("refreshing token: %w", err)
		}
		token = tok
		if accID != "" {
			accountID = accID
		}
	}
	if accountID == "" {
		logger.WarnCF(
			"provider.codex",
			"No account id found for Codex request; backend may reject with 400",
			map[string]any{
				"requested_model": model,
				"resolved_model":  resolvedModel,
			},
		)
	}

	// Respect tools.web.prefer_native: only inject native search when the agent
	// loop passes options["native_search"]=true, so prefer_native=false means no injection.
	useNativeSearch := p.enableWebSearch && (options["native_search"] == true)
	params := buildCodexParams(messages, tools, resolvedModel, options, useNativeSearch)
	params.Stream = true

	body, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal Codex request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.baseURL+"/responses", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create Codex request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Originator", "codex_cli_rs")
	req.Header.Set("Openai-Beta", "responses=experimental")
	if accountID != "" {
		req.Header.Set("Chatgpt-Account-Id", accountID)
	}

	resp, err := p.httpClient.Do(req)
	if err != nil {
		logCodexFailure(err, model, resolvedModel, len(messages), len(tools), accountID)
		return nil, fmt.Errorf("codex API call: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		apiErr := codexErrorFromResponse(resp)
		logCodexFailure(apiErr, model, resolvedModel, len(messages), len(tools), accountID)
		return nil, fmt.Errorf("codex API call: %w", apiErr)
	}

	stream := common.WithStreamingReadIdleTimeout(resp.Body, codexStreamIdleTimeout)
	result, streamedText, err := parseCodexStream(stream)
	if err != nil {
		logCodexFailure(err, model, resolvedModel, len(messages), len(tools), accountID)
		return nil, fmt.Errorf("codex API call: %w", err)
	}
	if result == nil {
		fields := map[string]any{
			"requested_model":    model,
			"resolved_model":     resolvedModel,
			"messages_count":     len(messages),
			"tools_count":        len(tools),
			"account_id_present": accountID != "",
		}
		logger.ErrorCF("provider.codex", "Codex stream ended without completed response event", fields)
		return nil, fmt.Errorf("codex API call: stream ended without completed response")
	}

	parsed := orc.ParseResponseFromStruct(result)
	if parsed.Content == "" && streamedText != "" {
		parsed.Content = streamedText
	}
	return parsed, nil
}

func (p *CodexProvider) GetDefaultModel() string {
	return codexDefaultModel
}

func (p *CodexProvider) SupportsNativeSearch() bool {
	return p.enableWebSearch
}

// SupportsThinking implements providers.ThinkingCapable. The Codex backend
// accepts the Responses API reasoning effort, so configured thinking levels are
// forwarded instead of being dropped by the agent loop.
func (p *CodexProvider) SupportsThinking() bool {
	return true
}

func resolveCodexModel(model string) (string, string) {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return codexDefaultModel, "empty model"
	}

	if after, ok := strings.CutPrefix(m, "openai/"); ok {
		m = after
	} else if strings.Contains(m, "/") {
		return codexDefaultModel, "non-openai model namespace"
	}

	unsupportedPrefixes := []string{
		"glm",
		"claude",
		"anthropic",
		"gemini",
		"google",
		"moonshot",
		"kimi",
		"qwen",
		"deepseek",
		"llama",
		"meta-llama",
		"mistral",
		"grok",
		"xai",
		"zhipu",
	}
	for _, prefix := range unsupportedPrefixes {
		if strings.HasPrefix(m, prefix) {
			return codexDefaultModel, "unsupported model prefix"
		}
	}

	if strings.HasPrefix(m, "gpt-") || strings.HasPrefix(m, "o3") || strings.HasPrefix(m, "o4") {
		return m, ""
	}

	return codexDefaultModel, "unsupported model family"
}

func buildCodexParams(
	messages []Message, tools []ToolDefinition, model string, options map[string]any, enableWebSearch bool,
) orc.Request {
	inputItems, instructions := orc.TranslateMessages(messages)

	params := orc.Request{
		Model: model,
		Input: inputItems,
		Store: false,
	}

	if instructions != "" {
		params.Instructions = instructions
	} else {
		// ChatGPT Codex backend requires instructions to be present.
		params.Instructions = defaultCodexInstructions
	}

	// Prompt caching: pass a stable cache key so OpenAI can bucket requests
	// and reuse prefix KV cache across calls with the same key.
	// See: https://platform.openai.com/docs/guides/prompt-caching
	if cacheKey, ok := options["prompt_cache_key"].(string); ok && cacheKey != "" {
		params.PromptCacheKey = cacheKey
	}

	if len(tools) > 0 || enableWebSearch {
		params.Tools = orc.TranslateTools(tools, enableWebSearch)
	}

	applyCodexThinkingControl(&params, model, options)

	return params
}

// applyCodexThinkingControl maps PicoClaw thinking levels to the Responses API
// reasoning effort understood by the Codex backend. "off" and "adaptive" are
// omitted, matching the OpenAI Responses mapping used elsewhere: effort "none"
// is rejected by some reasoning models, and "adaptive" has no OpenAI equivalent.
func applyCodexThinkingControl(params *orc.Request, model string, options map[string]any) {
	raw, ok := options["thinking_level"].(string)
	if !ok {
		return
	}

	switch level := strings.ToLower(strings.TrimSpace(raw)); level {
	case "low", "medium", "high", "xhigh":
		params.Reasoning = &orc.Reasoning{Effort: level}
	case "adaptive":
		logger.WarnCF(
			"provider.codex",
			`thinking_level="adaptive" is not supported by the OpenAI Codex backend; using model default reasoning effort`,
			map[string]any{
				"model":          model,
				"thinking_level": level,
			},
		)
	}
}

// parseCodexStream consumes the Responses API SSE stream and returns the
// completed response plus the text accumulated from output_text deltas.
func parseCodexStream(reader io.Reader) (*orc.Response, string, error) {
	var result *orc.Response
	var streamedText strings.Builder
	streamedOutputItems := make([]orc.OutputItem, 0)

	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 10*1024*1024)
	var event, data string

	process := func() error {
		if data == "" {
			return nil
		}
		var payload struct {
			Type     string          `json:"type"`
			Delta    string          `json:"delta"`
			Message  string          `json:"message"`
			Item     *orc.OutputItem `json:"item"`
			Response *orc.Response   `json:"response"`
		}
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			return fmt.Errorf("failed to decode Codex stream event: %w", err)
		}
		typ := payload.Type
		if typ == "" {
			typ = event
		}
		switch typ {
		case "response.output_text.delta":
			streamedText.WriteString(payload.Delta)
		case "response.output_item.done":
			if payload.Item != nil && payload.Item.Type != "" {
				streamedOutputItems = append(streamedOutputItems, *payload.Item)
			}
		case "response.completed", "response.failed", "response.incomplete":
			if payload.Response != nil && payload.Response.ID != "" {
				result = payload.Response
			}
		case "error":
			return &CodexAPIError{
				StatusCode: http.StatusOK,
				Type:       "stream_error",
				Message:    payload.Message,
			}
		}
		return nil
	}

	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			item := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if item == "[DONE]" {
				return finishCodexStream(result, streamedOutputItems, streamedText.String())
			}
			if data != "" {
				data += "\n"
			}
			data += item
		case line == "":
			if err := process(); err != nil {
				return nil, "", err
			}
			event, data = "", ""
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, "", fmt.Errorf("reading Codex stream: %w", err)
	}
	if err := process(); err != nil {
		return nil, "", err
	}
	return finishCodexStream(result, streamedOutputItems, streamedText.String())
}

func finishCodexStream(
	result *orc.Response, streamedOutputItems []orc.OutputItem, streamedText string,
) (*orc.Response, string, error) {
	if result != nil && len(result.Output) == 0 && len(streamedOutputItems) > 0 {
		result.Output = streamedOutputItems
	}
	return result, streamedText, nil
}

// codexErrorFromResponse decodes the backend error body into a CodexAPIError.
func codexErrorFromResponse(resp *http.Response) *CodexAPIError {
	apiErr := &CodexAPIError{
		StatusCode: resp.StatusCode,
		RequestID:  resp.Header.Get("X-Request-ID"),
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return apiErr
	}
	var payload struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    string `json:"code"`
			Param   string `json:"param"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err == nil {
		apiErr.Message = payload.Error.Message
		apiErr.Type = payload.Error.Type
		apiErr.Code = payload.Error.Code
		apiErr.Param = payload.Error.Param
	}
	if apiErr.Message == "" {
		apiErr.Message = common.ResponsePreview(body, 512)
	}
	return apiErr
}

func logCodexFailure(
	err error, model, resolvedModel string, messagesCount, toolsCount int, accountID string,
) {
	fields := map[string]any{
		"requested_model":    model,
		"resolved_model":     resolvedModel,
		"messages_count":     messagesCount,
		"tools_count":        toolsCount,
		"account_id_present": accountID != "",
		"error":              err.Error(),
	}
	var apiErr *CodexAPIError
	if errors.As(err, &apiErr) {
		fields["status_code"] = apiErr.StatusCode
		fields["api_type"] = apiErr.Type
		fields["api_code"] = apiErr.Code
		fields["api_param"] = apiErr.Param
		fields["api_message"] = apiErr.Message
		if apiErr.StatusCode == 400 {
			fields["hint"] = "verify account id header and model compatibility for codex backend"
		}
		if apiErr.RequestID != "" {
			fields["request_id"] = apiErr.RequestID
		}
	}
	logger.ErrorCF("provider.codex", "Codex API call failed", fields)
}

func CreateCodexTokenSource() func() (string, string, error) {
	return func() (string, string, error) {
		cred, err := auth.GetCredential("openai")
		if err != nil {
			return "", "", fmt.Errorf("loading auth credentials: %w", err)
		}
		if cred == nil {
			return "", "", fmt.Errorf("no credentials for openai. Run: picoclaw auth login --provider openai")
		}

		if cred.AuthMethod == "oauth" && cred.NeedsRefresh() && cred.RefreshToken != "" {
			oauthCfg := auth.OpenAIOAuthConfig()
			refreshed, err := auth.RefreshAccessToken(cred, oauthCfg)
			if err != nil {
				return "", "", fmt.Errorf("refreshing token: %w", err)
			}
			if refreshed.AccountID == "" {
				refreshed.AccountID = cred.AccountID
			}
			if err := auth.SetCredential("openai", refreshed); err != nil {
				return "", "", fmt.Errorf("saving refreshed token: %w", err)
			}
			return refreshed.AccessToken, refreshed.AccountID, nil
		}

		return cred.AccessToken, cred.AccountID, nil
	}
}
