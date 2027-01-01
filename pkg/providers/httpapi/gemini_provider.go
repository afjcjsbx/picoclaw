package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers/common"
	"github.com/afjcjsbx/picoclaw/pkg/providers/protocoltypes"
)

// Type aliases for Gemini wire types defined in pkg/providers/common.
// All providers that emit Gemini-format requests share these types so that
// the same JSON is produced from a single definition.
type (
	geminiContent                 = common.GeminiContent
	geminiPart                    = common.GeminiPart
	geminiInlineData              = common.GeminiInlineData
	geminiFunctionResponse        = common.GeminiFunctionResponse
	geminiFunctionResponsePart    = common.GeminiFunctionResponsePart
	geminiTool                    = common.GeminiTool
	geminiFunctionDeclaration     = common.GeminiFunctionDeclaration
	geminiGenerateContentResponse = common.GeminiGenerateContentResponse
)

const (
	geminiDefaultAPIBase                = "https://generativelanguage.googleapis.com/v1beta"
	geminiDefaultModel                  = "gemini-2.0-flash"
	geminiDefaultStreamingReadIdleLimit = 5 * time.Minute
)

type GeminiProvider struct {
	apiKey        string
	apiBase       string
	httpClient    *http.Client
	extraBody     map[string]any
	customHeaders map[string]string
	userAgent     string
	session       common.SessionHeader
}

func NewGeminiProvider(
	apiKey string,
	apiBase string,
	proxy string,
	userAgent string,
	requestTimeoutSeconds int,
	extraBody map[string]any,
	customHeaders map[string]string,
) *GeminiProvider {
	if strings.TrimSpace(apiBase) == "" {
		apiBase = geminiDefaultAPIBase
	}
	client := common.NewHTTPClient(proxy)
	if requestTimeoutSeconds > 0 {
		client.Timeout = time.Duration(requestTimeoutSeconds) * time.Second
	}

	return &GeminiProvider{
		apiKey:        strings.TrimSpace(apiKey),
		apiBase:       strings.TrimRight(strings.TrimSpace(apiBase), "/"),
		httpClient:    client,
		extraBody:     maps.Clone(extraBody),
		customHeaders: maps.Clone(customHeaders),
		userAgent:     strings.TrimSpace(userAgent),
	}
}

func (p *GeminiProvider) GetDefaultModel() string {
	return geminiDefaultModel
}

// AcceptsFileMedia reports whether file media refs are streamed into the
// request's inlineData fields.
func (p *GeminiProvider) AcceptsFileMedia() bool { return p != nil }

func (p *GeminiProvider) SupportsThinking() bool {
	return true
}

func (p *GeminiProvider) Chat(
	ctx context.Context,
	messages []Message,
	tools []ToolDefinition,
	model string,
	options map[string]any,
) (*LLMResponse, error) {
	if p.apiBase == "" {
		return nil, fmt.Errorf("API base not configured")
	}

	model = normalizeGeminiModel(model)
	requestBody := p.buildRequestBody(messages, tools, model, options)
	url := fmt.Sprintf("%s/models/%s:generateContent", p.apiBase, model)
	req, err := common.NewJSONRequest(ctx, http.MethodPost, url, requestBody, common.WithStreamedStrings())
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	p.applyHeaders(req, options)

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, common.HandleErrorResponse(resp, p.apiBase)
	}

	var apiResp geminiGenerateContentResponse
	if err := json.NewDecoder(resp.Body).Decode(&apiResp); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}

	return parseGeminiResponse(&apiResp), nil
}

func (p *GeminiProvider) ChatStream(
	ctx context.Context,
	messages []Message,
	tools []ToolDefinition,
	model string,
	options map[string]any,
	onChunk func(accumulated string),
) (*LLMResponse, error) {
	return p.ChatStreamEvents(
		ctx,
		messages,
		tools,
		model,
		options,
		func(chunk StreamChunk) {
			if onChunk != nil && strings.TrimSpace(chunk.Content) != "" {
				onChunk(chunk.Content)
			}
		},
	)
}

func (p *GeminiProvider) ChatStreamEvents(
	ctx context.Context,
	messages []Message,
	tools []ToolDefinition,
	model string,
	options map[string]any,
	onChunk func(StreamChunk),
) (*LLMResponse, error) {
	if p.apiBase == "" {
		return nil, fmt.Errorf("API base not configured")
	}

	model = normalizeGeminiModel(model)
	requestBody := p.buildRequestBody(messages, tools, model, options)
	url := fmt.Sprintf("%s/models/%s:streamGenerateContent?alt=sse", p.apiBase, model)
	req, err := common.NewJSONRequest(ctx, http.MethodPost, url, requestBody, common.WithStreamedStrings())
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	p.applyHeaders(req, options)
	req.Header.Set("Accept", "text/event-stream")

	// Streaming should not use a whole-request timeout; context cancellation is the guard.
	streamClient := &http.Client{Transport: p.httpClient.Transport}
	resp, err := streamClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, common.HandleErrorResponse(resp, p.apiBase)
	}

	return parseGeminiStreamResponse(ctx,
		withGeminiStreamingReadIdleTimeout(resp.Body,
			geminiDefaultStreamingReadIdleLimit),
		onChunk)
}

func withGeminiStreamingReadIdleTimeout(body io.ReadCloser, timeout time.Duration) io.ReadCloser {
	return common.WithStreamingReadIdleTimeout(body, timeout)
}

// SetSessionHeader makes every request carry options["session_key"] (or
// fallback when absent) in the named header; an explicit custom header wins.
func (p *GeminiProvider) SetSessionHeader(name, fallback string) {
	p.session = common.SessionHeader{Name: strings.TrimSpace(name), Fallback: fallback}
}

func (p *GeminiProvider) applyHeaders(req *http.Request, options map[string]any) {
	req.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		req.Header.Set("X-Goog-Api-Key", p.apiKey)
	}
	if p.userAgent != "" {
		req.Header.Set("User-Agent", p.userAgent)
	}
	for k, v := range p.customHeaders {
		if strings.TrimSpace(k) == "" {
			continue
		}
		req.Header.Set(k, v)
	}
	p.session.Apply(req.Header, options)
}

func (p *GeminiProvider) buildRequestBody(
	messages []Message,
	tools []ToolDefinition,
	model string,
	options map[string]any,
) map[string]any {
	toolCallNames := make(map[string]string)
	mediaFns := &common.GeminiMediaFns{
		BuildInlineMediaParts: buildInlineMediaParts,
		BuildFunctionResponse: buildGeminiFunctionResponse,
	}
	contents, systemParts := common.BuildGeminiContents(messages, toolCallNames, mediaFns)

	body := map[string]any{
		"contents": contents,
	}
	if len(systemParts) > 0 {
		body["systemInstruction"] = &geminiContent{Parts: systemParts}
	}

	if len(tools) > 0 {
		useJSONSchema := common.GeminiAcceptsParametersJSONSchema(p.apiBase)
		funcDecls := make([]geminiFunctionDeclaration, 0, len(tools))
		for _, t := range tools {
			if t.Type != "function" {
				continue
			}
			decl := geminiFunctionDeclaration{
				Name:        t.Function.Name,
				Description: t.Function.Description,
			}
			if useJSONSchema {
				schema, err := common.PrepareSchemaForGeminiJSONSchema(t.Function.Parameters)
				if err != nil {
					logger.DebugCF("gemini", "tool schema sent without $ref inlining", map[string]any{
						"tool":  t.Function.Name,
						"error": err.Error(),
					})
				}
				decl.ParametersJSONSchema = schema
			} else {
				decl.Parameters = common.SanitizeSchemaForGoogle(t.Function.Parameters)
			}
			funcDecls = append(funcDecls, decl)
		}
		if len(funcDecls) > 0 {
			body["tools"] = []geminiTool{{FunctionDeclarations: funcDecls}}
		}
	}

	generationConfig := make(map[string]any)
	if val, ok := options["max_tokens"]; ok {
		if maxTokens, ok := val.(int); ok && maxTokens > 0 {
			generationConfig["maxOutputTokens"] = maxTokens
		} else if maxTokens, ok := val.(float64); ok && maxTokens > 0 {
			generationConfig["maxOutputTokens"] = int(maxTokens)
		}
	}
	if temp, ok := options["temperature"].(float64); ok {
		generationConfig["temperature"] = temp
	}

	if thinkingConfig := buildGeminiThinkingConfig(model, options); len(thinkingConfig) > 0 {
		generationConfig["thinkingConfig"] = thinkingConfig
	}

	if len(generationConfig) > 0 {
		body["generationConfig"] = generationConfig
	}

	for k, v := range p.extraBody {
		body[k] = v
	}

	return body
}

func normalizeGeminiModel(model string) string {
	model = strings.TrimSpace(model)
	model = strings.TrimPrefix(model, "models/")
	if _, modelID, found := strings.Cut(model, "/"); found && modelID != "" {
		return modelID
	}
	if model == "" {
		return geminiDefaultModel
	}
	return model
}

func mapGeminiThinkingLevel(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "minimal", "off":
		return "minimal"
	case "low":
		return "low"
	case "medium":
		return "medium"
	case "high", "xhigh", "adaptive":
		return "high"
	default:
		return ""
	}
}

func buildGeminiThinkingConfig(model string, options map[string]any) map[string]any {
	if !geminiModelSupportsThinkingConfig(model) {
		return nil
	}

	config := map[string]any{}
	rawLevel, _ := options["thinking_level"].(string)
	rawLevel = strings.ToLower(strings.TrimSpace(rawLevel))
	if rawLevel == "" {
		// Align with agent-level default: unset means ThinkingOff.
		rawLevel = "off"
	}

	includeThoughts := rawLevel != "off" && rawLevel != "minimal"
	config["includeThoughts"] = includeThoughts

	if isGemini25Model(model) {
		if isGemini25ProModel(model) && (rawLevel == "off" || rawLevel == "minimal") {
			// Gemini 2.5 Pro cannot disable thinking; keep model-default thinking.
			return config
		}
		if budget, ok := mapGeminiThinkingBudget(rawLevel); ok {
			config["thinkingBudget"] = budget
		}
		return config
	}

	if isGemini3ProModel(model) && (rawLevel == "off" || rawLevel == "minimal") {
		// Gemini 3.x Pro does not support minimal thinking level.
		return config
	}

	if thinkingLevel := mapGeminiThinkingLevel(rawLevel); thinkingLevel != "" {
		config["thinkingLevel"] = thinkingLevel
	}
	return config
}

func geminiModelSupportsThinkingConfig(model string) bool {
	lowerModel := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(lowerModel, "gemini-3") || isGemini25Model(lowerModel)
}

func isGemini25Model(model string) bool {
	lowerModel := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(lowerModel, "gemini-2.5") || strings.Contains(lowerModel, "gemini-25")
}

func isGemini25ProModel(model string) bool {
	lowerModel := strings.ToLower(strings.TrimSpace(model))
	return isGemini25Model(lowerModel) && strings.Contains(lowerModel, "pro")
}

func isGemini3ProModel(model string) bool {
	lowerModel := strings.ToLower(strings.TrimSpace(model))
	return strings.Contains(lowerModel, "gemini-3") && strings.Contains(lowerModel, "pro")
}

func mapGeminiThinkingBudget(level string) (int, bool) {
	level = strings.ToLower(strings.TrimSpace(level))
	if level == "" {
		return 0, false
	}

	switch level {
	case "adaptive":
		return -1, true
	case "minimal":
		return 0, true
	case "off":
		return 0, true
	case "low":
		return 1024, true
	case "medium":
		return 4096, true
	case "high":
		return 8192, true
	case "xhigh":
		return 16384, true
	default:
		return 0, false
	}
}

func parseGeminiResponse(resp *geminiGenerateContentResponse) *LLMResponse {
	contentParts := make([]string, 0)
	reasoningParts := make([]string, 0)
	toolCalls := make([]ToolCall, 0)
	finishReason := ""

	for _, candidate := range resp.Candidates {
		for _, part := range candidate.Content.Parts {
			if part.Text != "" {
				if part.Thought {
					reasoningParts = append(reasoningParts, part.Text)
				} else {
					contentParts = append(contentParts, part.Text)
				}
			}
			if part.FunctionCall != nil {
				tc := buildGeminiToolCall(part)
				if strings.TrimSpace(tc.ID) == "" {
					tc.ID = protocoltypes.FallbackToolCallID(tc, len(toolCalls))
				}
				toolCalls = append(toolCalls, tc)
			}
		}
		if candidate.FinishReason != "" {
			finishReason = candidate.FinishReason
		}
	}

	var usage *UsageInfo
	if resp.UsageMetadata.TotalTokenCount > 0 {
		usage = &UsageInfo{
			PromptTokens:     resp.UsageMetadata.PromptTokenCount,
			CompletionTokens: resp.UsageMetadata.CandidatesTokenCount + resp.UsageMetadata.ThoughtsTokenCount,
			TotalTokens:      resp.UsageMetadata.TotalTokenCount,
			ReasoningTokens:  resp.UsageMetadata.ThoughtsTokenCount,
		}
	}

	return &LLMResponse{
		Content:          strings.Join(contentParts, ""),
		ReasoningContent: strings.Join(reasoningParts, ""),
		ToolCalls:        toolCalls,
		FinishReason:     common.NormalizeGeminiFinishReason(finishReason, len(toolCalls)),
		Usage:            usage,
	}
}

func parseGeminiStreamResponse(
	ctx context.Context,
	reader io.Reader,
	onChunk func(StreamChunk),
) (*LLMResponse, error) {
	return common.ParseGeminiSSEBody(ctx, reader, geminiExtractSSEChunk, onChunk)
}

func geminiExtractSSEChunk(data string) (*common.GeminiGenerateContentResponse, error) {
	var chunk common.GeminiGenerateContentResponse
	if err := json.Unmarshal([]byte(data), &chunk); err != nil {
		return nil, fmt.Errorf("invalid gemini stream chunk: %w", err)
	}
	return &chunk, nil
}

func buildGeminiToolCall(part geminiPart) ToolCall {
	if part.FunctionCall == nil {
		return ToolCall{}
	}

	args := part.FunctionCall.Args
	if args == nil {
		args = make(map[string]any)
	}
	argsJSON, _ := json.Marshal(args)
	thoughtSignature := common.ExtractPartThoughtSignature(part.ThoughtSignature, part.ThoughtSignatureSnake)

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

func buildInlineMediaParts(media []string) []geminiPart {
	parts := make([]geminiPart, 0, len(media))
	for _, mediaURL := range media {
		if ref, ok := common.ParseFileMediaRef(mediaURL); ok {
			mimeType := inlineMediaMIME(ref.MIME)
			if mimeType == "" {
				continue
			}
			data := common.FileMediaData(ref)
			if data == nil {
				continue
			}
			parts = append(parts, geminiPart{
				InlineData: &geminiInlineData{
					MIMEType: mimeType,
					Data:     data,
				},
			})
			continue
		}
		mimeType, data, ok := parseBase64DataURL(mediaURL)
		if !ok || (!strings.HasPrefix(mimeType, "image/") && !strings.HasPrefix(mimeType, "audio/")) {
			continue
		}
		parts = append(parts, geminiPart{
			InlineData: &geminiInlineData{
				MIMEType: mimeType,
				Data:     data,
			},
		})
	}
	return parts
}

// inlineMediaMIME returns the MIME type for an inlineData media part when it is
// an image or audio clip Gemini accepts inline, or "" otherwise.
func inlineMediaMIME(mime string) string {
	mimeType, _, _ := strings.Cut(mime, ";")
	mimeType = strings.TrimSpace(mimeType)
	if !strings.HasPrefix(mimeType, "image/") && !strings.HasPrefix(mimeType, "audio/") {
		return ""
	}
	return mimeType
}

func buildGeminiFunctionResponse(
	toolName string,
	toolCallID string,
	result string,
	media []string,
) *geminiFunctionResponse {
	response := &geminiFunctionResponse{
		ID:   toolCallID,
		Name: toolName,
		Response: map[string]any{
			"result": result,
		},
	}

	if parts := buildFunctionResponseMediaParts(media); len(parts) > 0 {
		response.Parts = parts
	}

	return response
}

func buildFunctionResponseMediaParts(media []string) []geminiFunctionResponsePart {
	parts := make([]geminiFunctionResponsePart, 0, len(media))
	for i, mediaURL := range media {
		if ref, ok := common.ParseFileMediaRef(mediaURL); ok {
			data := common.FileMediaData(ref)
			if data == nil {
				continue
			}
			mimeType, _, _ := strings.Cut(ref.MIME, ";")
			mimeType = strings.TrimSpace(mimeType)
			parts = append(parts, geminiFunctionResponsePart{
				InlineData: &geminiInlineData{
					MIMEType:    mimeType,
					Data:        data,
					DisplayName: defaultFunctionResponseDisplayName(mimeType, i+1),
				},
			})
			continue
		}
		mimeType, data, ok := parseBase64DataURL(mediaURL)
		if !ok {
			continue
		}
		parts = append(parts, geminiFunctionResponsePart{
			InlineData: &geminiInlineData{
				MIMEType:    mimeType,
				Data:        data,
				DisplayName: defaultFunctionResponseDisplayName(mimeType, i+1),
			},
		})
	}
	return parts
}

func defaultFunctionResponseDisplayName(mimeType string, index int) string {
	suffix := "bin"
	switch strings.ToLower(strings.TrimSpace(mimeType)) {
	case "image/png":
		suffix = "png"
	case "image/jpeg":
		suffix = "jpg"
	case "image/webp":
		suffix = "webp"
	case "application/pdf":
		suffix = "pdf"
	case "text/plain":
		suffix = "txt"
	}
	return fmt.Sprintf("attachment-%d.%s", index, suffix)
}

func parseBase64DataURL(mediaURL string) (mimeType string, data string, ok bool) {
	if !strings.HasPrefix(mediaURL, "data:") {
		return "", "", false
	}

	payload := strings.TrimPrefix(mediaURL, "data:")
	header, data, found := strings.Cut(payload, ",")
	if !found {
		return "", "", false
	}
	mimeType, params, _ := strings.Cut(header, ";")
	mimeType = strings.TrimSpace(mimeType)
	data = strings.TrimSpace(data)
	if mimeType == "" || data == "" {
		return "", "", false
	}
	if !strings.Contains(strings.ToLower(params), "base64") {
		return "", "", false
	}
	return mimeType, data, true
}
