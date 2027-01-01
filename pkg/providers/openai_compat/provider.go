package openai_compat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers/common"
	"github.com/afjcjsbx/picoclaw/pkg/providers/messageutil"
	orc "github.com/afjcjsbx/picoclaw/pkg/providers/openai_responses_common"
	"github.com/afjcjsbx/picoclaw/pkg/providers/protocoltypes"
)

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

type Provider struct {
	apiKey         string
	apiBase        string
	providerName   string
	maxTokensField string // Field name for max tokens (e.g., "max_completion_tokens" for o1/glm models)
	httpClient     *http.Client
	extraBody      map[string]any // Additional fields to inject into request body
	providerSort   string         // OpenRouter provider routing sort: price|throughput|latency
	customHeaders  map[string]string
	userAgent      string
	session        common.SessionHeader

	// reasoningReplayModel is the upstream model ID this provider instance serves.
	// It lets the DeepSeek reasoning contract follow the model family even when the
	// provider name does not say "deepseek" (OpenCode Go multiplexes many models).
	reasoningReplayModel string
	// reasoningRejected records models whose endpoint rejected the reasoning fields
	// we sent. The next request strips them so a strict gateway is not probed twice.
	reasoningRejected sync.Map // normalized model ID -> struct{}
}

type Option func(*Provider)

const (
	defaultRequestTimeout           = common.DefaultRequestTimeout
	defaultStreamingReadIdleTimeout = 5 * time.Minute
)

var stripModelPrefixProviders = map[string]struct{}{
	"litellm":     {},
	"nearai":      {},
	"venice":      {},
	"moonshot":    {},
	"groq":        {},
	"ollama":      {},
	"deepseek":    {},
	"google":      {},
	"openrouter":  {},
	"siliconflow": {},
	"zhipu":       {},
	"mistral":     {},
	"vivgrid":     {},
	"minimax":     {},
	"novita":      {},
	"lmstudio":    {},
}

func WithMaxTokensField(maxTokensField string) Option {
	return func(p *Provider) {
		p.maxTokensField = maxTokensField
	}
}

func WithUserAgent(userAgent string) Option {
	return func(p *Provider) {
		p.userAgent = userAgent
	}
}

func WithRequestTimeout(timeout time.Duration) Option {
	return func(p *Provider) {
		if timeout > 0 {
			p.httpClient.Timeout = timeout
		}
	}
}

func WithExtraBody(extraBody map[string]any) Option {
	return func(p *Provider) {
		p.extraBody = extraBody
	}
}

// WithProviderSort sets the OpenRouter provider routing sort order.
// Supported values are "price", "throughput", and "latency".
func WithProviderSort(providerSort string) Option {
	return func(p *Provider) {
		p.providerSort = strings.TrimSpace(providerSort)
	}
}

func WithCustomHeaders(customHeaders map[string]string) Option {
	return func(p *Provider) {
		p.customHeaders = customHeaders
	}
}

func NewProvider(apiKey, apiBase, proxy string, opts ...Option) *Provider {
	p := &Provider{
		apiKey:     apiKey,
		apiBase:    strings.TrimRight(apiBase, "/"),
		httpClient: common.NewHTTPClient(proxy),
	}

	for _, opt := range opts {
		if opt != nil {
			opt(p)
		}
	}

	return p
}

// nativeSearchEnabled reports whether the native web search tool should be injected.
// When fallback uses a different provider (e.g. DeepSeek), that provider must not
// inject web_search_preview.
func (p *Provider) nativeSearchEnabled(options map[string]any) bool {
	nativeSearch, ok := options["native_search"].(bool)
	if !ok {
		// If the option is present but not a bool, log a warning and
		// treat it as false — web_search_preview must not be injected
		// when the caller cannot express a well-typed intent.
		if _, present := options["native_search"]; present {
			logger.WarnCF(
				"provider.openai_compat",
				"native_search option has unexpected type, ignoring",
				map[string]any{
					"type": fmt.Sprintf("%T", options["native_search"]),
				},
			)
		}
	}
	return nativeSearch && isNativeSearchHost(p.apiBase)
}

// buildRequestBody constructs the common request body for Chat and ChatStream.
func (p *Provider) buildRequestBody(
	messages []Message, tools []ToolDefinition, model string, options map[string]any,
) map[string]any {
	return p.buildRequestBodyWithReasoning(messages, tools, model, options, false)
}

// buildRequestBodyWithReasoning is buildRequestBody plus a strict-gateway fallback:
// when suppressReasoning is true the assistant reasoning traces are stripped from
// the wire messages and every reasoning request field (thinking, reasoning_effort,
// and extra_body overrides) is removed from the body. This is used once after a
// provider rejects those fields, then the rejection is remembered for the model.
func (p *Provider) buildRequestBodyWithReasoning(
	messages []Message, tools []ToolDefinition, model string, options map[string]any, suppressReasoning bool,
) map[string]any {
	model = normalizeModel(model, p.apiBase)

	var preparedMessages []Message
	if suppressReasoning {
		preparedMessages = stripReasoningMessages(messages)
	} else {
		preparedMessages = p.prepareMessagesForRequest(messages, model)
	}

	requestBody := map[string]any{
		"model": model,
		"messages": common.SerializeMessagesWithOptions(
			preparedMessages,
			common.SerializeOptions{
				GeminiThoughtSignatureFallback: isGeminiHost(p.apiBase),
			},
		),
	}

	nativeSearch := p.nativeSearchEnabled(options)
	if len(tools) > 0 || nativeSearch {
		requestBody["tools"] = buildToolsList(tools, nativeSearch)
		requestBody["tool_choice"] = "auto"
	}

	if maxTokens, ok := common.AsInt(options["max_tokens"]); ok {
		fieldName := p.maxTokensField
		if fieldName == "" {
			lowerModel := strings.ToLower(model)
			if strings.Contains(lowerModel, "glm") || strings.Contains(lowerModel, "o1") ||
				strings.Contains(lowerModel, "gpt-5") {
				fieldName = "max_completion_tokens"
			} else {
				fieldName = "max_tokens"
			}
		}
		requestBody[fieldName] = maxTokens
	}

	if temperature, ok := common.AsFloat(options["temperature"]); ok && !common.ModelDeprecatesTemperature(model) {
		lowerModel := strings.ToLower(model)
		if strings.Contains(lowerModel, "kimi") && strings.Contains(lowerModel, "k2") {
			requestBody["temperature"] = 1.0
		} else {
			requestBody["temperature"] = temperature
		}
	}

	// Prompt caching: pass a stable cache key so OpenAI can bucket requests
	// with the same key and reuse prefix KV cache across calls.
	// Prompt caching is only supported by OpenAI-native endpoints.
	// Non-OpenAI providers reject unknown fields with 422 errors.
	if cacheKey, ok := options["prompt_cache_key"].(string); ok && cacheKey != "" {
		if supportsPromptCacheKey(p.apiBase) {
			requestBody["prompt_cache_key"] = cacheKey
		}
	}

	// OpenRouter only caches Anthropic models when asked to. A top-level
	// cache_control lets it move the breakpoint forward as the conversation
	// grows, covering tools, system prompt and history.
	if isOpenRouterHost(p.apiBase) && isAnthropicModel(model) {
		requestBody["cache_control"] = map[string]any{"type": "ephemeral"}
	}

	if !suppressReasoning {
		p.applyThinkingControl(requestBody, model, options)
	}

	// Merge extra body fields configured per-provider/model.
	// These are injected last so they take precedence over defaults.
	maps.Copy(requestBody, p.extraBody)

	if suppressReasoning {
		deleteReasoningRequestFields(requestBody)
	}

	p.applyProviderSort(requestBody)

	return requestBody
}

// deleteReasoningRequestFields removes every request-level reasoning control a
// strict gateway may reject. Message-level reasoning_content is stripped by
// stripReasoningMessages; extra_body can reintroduce these keys, so the cleanup
// runs after the merge.
func deleteReasoningRequestFields(body map[string]any) {
	for _, key := range []string{"thinking", "reasoning_effort", "reasoning", "enable_thinking"} {
		delete(body, key)
	}
}

// applyProviderSort injects OpenRouter's provider routing preference. It is
// applied after extra_body so an explicitly configured provider.sort always
// wins, while other provider routing fields (for example order or only) are
// preserved.
func (p *Provider) applyProviderSort(requestBody map[string]any) {
	if !p.supportsProviderSort() {
		return
	}

	providerSort, err := common.NormalizeProviderSort(p.providerSort)
	if err != nil || providerSort == "" {
		return
	}

	providerConfig := map[string]any{}
	if raw, exists := requestBody["provider"]; exists {
		existing, ok := raw.(map[string]any)
		if !ok {
			return
		}
		if _, hasSort := existing["sort"]; hasSort {
			return
		}
		// Copy the extra_body map so concurrent requests do not write to
		// shared configuration state.
		providerConfig = make(map[string]any, len(existing)+1)
		maps.Copy(providerConfig, existing)
	}

	providerConfig["sort"] = providerSort
	requestBody["provider"] = providerConfig
}

func (p *Provider) supportsProviderSort() bool {
	return p.providerName == "openrouter" || isOpenRouterHost(p.apiBase)
}

func (p *Provider) applyThinkingControl(requestBody map[string]any, model string, options map[string]any) {
	level, ok := normalizedThinkingLevel(options)

	// OpenCode Go serves DeepSeek models over the generic chat route, so the
	// provider name alone cannot identify DeepSeek's thinking contract. Send
	// the toggle explicitly on every request: DeepSeek V4 defaults thinking ON
	// when it is omitted and then requires reasoning_content echoes, which is
	// the trap this branch avoids.
	if p.isOpenCodeGoDeepSeekModel(model) && isDeepSeekThinkingModel(model) {
		if !ok {
			level = "enabled"
		}
		p.applyDeepSeekThinkingControl(requestBody, level, true)
		return
	}

	if !ok {
		return
	}

	if p.SupportsThinking() {
		p.applyDeepSeekThinkingControl(requestBody, level, false)
		return
	}

	if level != "off" {
		return
	}

	switch p.thinkingControlKind(model) {
	case "thinking_type":
		requestBody["thinking"] = map[string]any{"type": "disabled"}
	case "enable_thinking":
		requestBody["enable_thinking"] = false
	}
}

func (p *Provider) applyDeepSeekThinkingControl(requestBody map[string]any, level string, alwaysEmit bool) {
	switch level {
	case "off":
		requestBody["thinking"] = map[string]any{"type": "disabled"}
	case "enabled":
		requestBody["thinking"] = map[string]any{"type": "enabled"}
	case "low", "medium", "high":
		requestBody["thinking"] = map[string]any{"type": "enabled"}
		requestBody["reasoning_effort"] = "high"
	case "xhigh":
		requestBody["thinking"] = map[string]any{"type": "enabled"}
		requestBody["reasoning_effort"] = "max"
	case "adaptive":
		if alwaysEmit {
			requestBody["thinking"] = map[string]any{"type": "enabled"}
			return
		}
		logger.WarnCF("provider.openai_compat",
			`DeepSeek does not support thinking_level="adaptive"; using provider default thinking behavior`,
			map[string]any{
				"provider":       p.providerName,
				"api_base":       p.apiBase,
				"thinking_level": level,
			},
		)
	}
}

func normalizedThinkingLevel(options map[string]any) (string, bool) {
	raw, ok := options["thinking_level"].(string)
	if !ok {
		return "", false
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "off", "low", "medium", "high", "xhigh", "adaptive":
		return strings.ToLower(strings.TrimSpace(raw)), true
	default:
		return "", false
	}
}

func (p *Provider) thinkingControlKind(model string) string {
	providerName := strings.ToLower(strings.TrimSpace(p.providerName))
	lowerModel := strings.ToLower(strings.TrimSpace(model))

	switch providerName {
	case "volcengine", "byteplus":
		return "thinking_type"
	case "zhipu", "zai":
		return "thinking_type"
	case "qwen", "qwen-portal", "qwen-intl", "qwen-international", "dashscope-intl", "qwen-us", "dashscope-us":
		return "enable_thinking"
	case "modelscope":
		if strings.Contains(lowerModel, "qwen") {
			return "enable_thinking"
		}
	}

	if providerName == "openai" || providerName == "" {
		if isVolcengineHost(p.apiBase) || strings.Contains(lowerModel, "doubao") {
			return "thinking_type"
		}
		if isDashScopeHost(p.apiBase) || strings.Contains(lowerModel, "qwen") {
			return "enable_thinking"
		}
	}

	return ""
}

// openRouterSession tags requests with x-session-id; OpenRouter caps it at 256 chars.
var openRouterSession = common.SessionHeader{Name: "x-session-id", MaxLen: 256}

func isOpenRouterHost(apiBase string) bool {
	return normalizedHostname(apiBase) == "openrouter.ai"
}

func isAnthropicModel(model string) bool {
	m := strings.ToLower(model)
	return strings.HasPrefix(m, "anthropic/") || strings.HasPrefix(m, "~anthropic/")
}

func isVolcengineHost(apiBase string) bool {
	host := normalizedHostname(apiBase)
	return host == "volcengine.com" || strings.HasSuffix(host, ".volcengine.com") ||
		host == "volces.com" || strings.HasSuffix(host, ".volces.com")
}

func isDashScopeHost(apiBase string) bool {
	host := normalizedHostname(apiBase)
	return host == "dashscope.aliyuncs.com" || strings.HasSuffix(host, ".dashscope.aliyuncs.com")
}

// isGeminiHost reports whether the endpoint is Google's Gemini API (native or
// OpenAI-compatible). Gemini 3 requires every functionCall part to carry a
// thought_signature; requests with unsigned parts are rejected with HTTP 400.
func isGeminiHost(apiBase string) bool {
	host := normalizedHostname(apiBase)
	return host == "generativelanguage.googleapis.com" ||
		strings.HasSuffix(host, ".generativelanguage.googleapis.com")
}

func normalizedHostname(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(parsed.Hostname()))
}

func (p *Provider) applyCustomHeaders(req *http.Request, options map[string]any) {
	common.SetOpenRouterAttribution(req)
	for k, v := range p.customHeaders {
		if strings.TrimSpace(k) == "" {
			continue
		}
		req.Header.Set(k, v)
	}
	p.session.Apply(req.Header, options)
	if isOpenRouterHost(p.apiBase) {
		// Sticky routing: keeps a conversation on the upstream provider that
		// holds its prompt cache, from the first request on.
		openRouterSession.Apply(req.Header, options)
	}
}

func (p *Provider) SetProviderName(providerName string) {
	p.providerName = strings.ToLower(strings.TrimSpace(providerName))
}

// SetReasoningReplayModel records the upstream model ID this provider serves.
// Some gateways (notably OpenCode Go) multiplex several model families under one
// provider name, so the model ID is the only reliable signal that DeepSeek's
// reasoning replay contract applies to the request.
func (p *Provider) SetReasoningReplayModel(model string) {
	p.reasoningReplayModel = strings.TrimSpace(model)
}

// SetProviderSort sets the OpenRouter provider routing sort order.
func (p *Provider) SetProviderSort(providerSort string) {
	p.providerSort = strings.TrimSpace(providerSort)
}

// SetSessionHeader makes every request carry options["session_key"] (or
// fallback when absent) in the named header; an explicit custom header wins.
func (p *Provider) SetSessionHeader(name, fallback string) {
	p.session = common.SessionHeader{Name: strings.TrimSpace(name), Fallback: fallback}
}

func (p *Provider) SupportsThinking() bool {
	if p == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(p.providerName), "deepseek") || isDeepSeekHost(p.apiBase) {
		return true
	}
	return p.isOpenCodeGoDeepSeekModel(p.reasoningReplayModel) &&
		isDeepSeekThinkingModel(p.reasoningReplayModel)
}

// ReplaysReasoningContent reports whether assistant reasoning_content is sent
// back in later requests. DeepSeek and MiMo keep it for tool rounds; every
// other OpenAI-compatible provider gets it stripped by prepareMessagesForRequest.
// OpenCode Go's DeepSeek models are included because the gateway multiplexes
// model families under a provider name that is not "deepseek".
func (p *Provider) ReplaysReasoningContent() bool {
	if p == nil {
		return true
	}
	return p.requiresToolRoundReasoningReplayFor(p.reasoningReplayModel)
}

func (p *Provider) prepareMessagesForRequest(messages []Message, model string) []Message {
	if len(messages) == 0 {
		return nil
	}

	if p.requiresToolRoundReasoningReplayFor(model) {
		return filterReasoningReplayMessages(messages)
	}
	return stripReasoningMessages(messages)
}

func (p *Provider) requiresToolRoundReasoningReplay() bool {
	return p.providerName == "deepseek" ||
		p.providerName == "mimo" ||
		isDeepSeekHost(p.apiBase) ||
		isMiMoHost(p.apiBase)
}

// requiresToolRoundReasoningReplayFor extends the provider/host rule with the
// model family. OpenCode Go routes DeepSeek V4 chat models through the same
// generic provider as Kimi/GLM, so without the model check PicoClaw strips the
// reasoning that DeepSeek's tool-call contract requires to be replayed.
func (p *Provider) requiresToolRoundReasoningReplayFor(model string) bool {
	if p == nil || p.reasoningRejectedFor(model) {
		return false
	}
	return p.requiresToolRoundReasoningReplay() || p.isOpenCodeGoDeepSeekModel(model)
}

func (p *Provider) isOpenCodeGoDeepSeekModel(model string) bool {
	if p == nil || !strings.EqualFold(strings.TrimSpace(p.providerName), "opencode-go") {
		return false
	}
	return isDeepSeekModel(model)
}

// isDeepSeekModel matches the DeepSeek family, including vendor-prefixed IDs
// such as deepseek/deepseek-v4.1-flash-1017. The version check is deliberately
// loose for replay: a V3 model simply has no reasoning content to replay.
func isDeepSeekModel(model string) bool {
	return strings.HasPrefix(deepSeekModelBase(model), "deepseek")
}

// isDeepSeekThinkingModel matches the DeepSeek models that expose the thinking
// toggle. V3 has no thinking mode; the versionless 2026-09 aliases do.
func isDeepSeekThinkingModel(model string) bool {
	m := deepSeekModelBase(model)
	if m == "" || strings.HasPrefix(m, "deepseek-v3") {
		return false
	}
	return strings.HasPrefix(m, "deepseek-v") || m == "deepseek-flash" || m == "deepseek-reasoner"
}

func deepSeekModelBase(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	return m
}

func (p *Provider) reasoningRejectedFor(model string) bool {
	if p == nil {
		return false
	}
	_, ok := p.reasoningRejected.Load(deepSeekModelBase(model))
	return ok
}

func (p *Provider) markReasoningRejected(model string) {
	p.reasoningRejected.Store(deepSeekModelBase(model), struct{}{})
}

func isDeepSeekHost(apiBase string) bool {
	parsed, err := url.Parse(strings.TrimSpace(apiBase))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	return host == "deepseek.com" || strings.HasSuffix(host, ".deepseek.com")
}

func isMiMoHost(apiBase string) bool {
	parsed, err := url.Parse(strings.TrimSpace(apiBase))
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	return host == "xiaomimimo.com" || strings.HasSuffix(host, ".xiaomimimo.com")
}

func filterReasoningReplayMessages(messages []Message) []Message {
	out := make([]Message, 0, len(messages))
	start := 0

	flush := func(end int) {
		if end <= start {
			return
		}
		out = append(out, filterReasoningReplayTurn(messages[start:end])...)
		start = end
	}

	for i := 1; i < len(messages); i++ {
		if messages[i].Role == "user" {
			flush(i)
		}
	}
	flush(len(messages))

	return out
}

func filterReasoningReplayTurn(messages []Message) []Message {
	hasToolInteraction := false
	for _, msg := range messages {
		if msg.Role == "tool" || (msg.Role == "assistant" && len(msg.ToolCalls) > 0) {
			hasToolInteraction = true
			break
		}
	}

	out := make([]Message, 0, len(messages))
	for _, msg := range messages {
		if messageutil.IsTransientAssistantThoughtMessage(msg) {
			continue
		}

		cloned := msg
		// DeepSeek and MiMo only require reasoning_content replay for turns
		// that participate in a tool interaction round. For plain assistant
		// turns between two user messages, the reasoning trace is ignored on
		// replay, so we strip it here.
		if cloned.Role == "assistant" && strings.TrimSpace(cloned.ReasoningContent) != "" && !hasToolInteraction {
			cloned.ReasoningContent = ""
		}
		if assistantMessageEmpty(cloned) {
			continue
		}
		out = append(out, cloned)
	}

	return out
}

func stripReasoningMessages(messages []Message) []Message {
	out := make([]Message, 0, len(messages))
	for _, msg := range messages {
		if messageutil.IsTransientAssistantThoughtMessage(msg) {
			continue
		}

		cloned := msg
		cloned.ReasoningContent = ""
		if assistantMessageEmpty(cloned) {
			continue
		}
		out = append(out, cloned)
	}
	return out
}

func assistantMessageEmpty(msg Message) bool {
	return msg.Role == "assistant" &&
		strings.TrimSpace(msg.Content) == "" &&
		strings.TrimSpace(msg.ReasoningContent) == "" &&
		len(msg.ToolCalls) == 0 &&
		len(msg.Media) == 0 &&
		len(msg.Attachments) == 0 &&
		strings.TrimSpace(msg.ToolCallID) == ""
}

// sentReasoningFields reports whether the request body carries reasoning state
// that a strict gateway could reject. Only such a request gets the one-shot
// fallback; a body with no reasoning fields would be identical after the retry.
func sentReasoningFields(body map[string]any) bool {
	for _, key := range []string{"thinking", "reasoning_effort", "reasoning", "enable_thinking"} {
		if _, ok := body[key]; ok {
			return true
		}
	}
	raw, err := json.Marshal(body["messages"])
	if err != nil {
		return false
	}
	var messages []map[string]any
	if err := json.Unmarshal(raw, &messages); err != nil {
		return false
	}
	for _, msg := range messages {
		if msg["role"] != "assistant" {
			continue
		}
		if reasoning, ok := msg["reasoning_content"].(string); ok && strings.TrimSpace(reasoning) != "" {
			return true
		}
	}
	return false
}

// isReasoningFieldRejection classifies a 400/422 that names one of the reasoning
// fields. A "reasoning_content must be passed back" error is the opposite of a
// rejection and must never trigger the strip-and-retry path.
func isReasoningFieldRejection(err error) bool {
	var httpErr *common.HTTPError
	if !errors.As(err, &httpErr) || httpErr == nil {
		return false
	}
	if httpErr.StatusCode != http.StatusBadRequest && httpErr.StatusCode != http.StatusUnprocessableEntity {
		return false
	}
	body := strings.ToLower(httpErr.BodyPreview)
	if body == "" {
		return false
	}
	fieldHit := strings.Contains(body, "reasoning_content") ||
		strings.Contains(body, "reasoning_effort") ||
		strings.Contains(body, "thinking") ||
		strings.Contains(body, "enable_thinking")
	if !fieldHit {
		return false
	}
	for _, phrase := range []string{
		"must be passed back", "must be provided", "must be present",
		"is required", "required field", "missing required",
	} {
		if strings.Contains(body, phrase) {
			return false
		}
	}
	for _, phrase := range []string{
		"extra inputs are not permitted", "unknown field", "no such field",
		"unsupported", "not supported", "does not support", "unexpected", "not allowed",
		"unrecognized", "additional properties", "invalid field", "invalid parameter",
		"invalid request", "not permitted", "not available",
	} {
		if strings.Contains(body, phrase) {
			return true
		}
	}
	return false
}

// shouldRetryWithoutReasoning records a reasoning-field rejection and reports
// whether the next request should be rebuilt without those fields. The record
// is per model, so later turns do not pay a failed request before succeeding.
func (p *Provider) shouldRetryWithoutReasoning(body map[string]any, model string, err error) bool {
	if !sentReasoningFields(body) || !isReasoningFieldRejection(err) {
		return false
	}
	var httpErr *common.HTTPError
	_ = errors.As(err, &httpErr)
	fields := map[string]any{"provider": p.providerName, "model": model}
	if httpErr != nil {
		fields["status"] = httpErr.StatusCode
		fields["body"] = httpErr.BodyPreview
	}
	logger.WarnCF("provider.openai_compat",
		"Provider rejected reasoning fields; retrying without them", fields)
	p.markReasoningRejected(model)
	return true
}

// sendChatRequest builds and sends one Chat Completions request. The streaming
// path uses a client without a whole-request timeout, as before; context
// cancellation still bounds it.
func (p *Provider) sendChatRequest(
	ctx context.Context, body map[string]any, stream bool, options map[string]any,
) (*http.Response, error) {
	req, err := common.NewJSONRequest(
		ctx, http.MethodPost, p.apiBase+"/chat/completions", body, common.WithStreamedStrings(),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	if p.userAgent != "" {
		req.Header.Set("User-Agent", p.userAgent)
	}
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	p.applyCustomHeaders(req, options)

	if stream {
		streamClient := &http.Client{Transport: p.httpClient.Transport}
		return streamClient.Do(req)
	}
	return p.httpClient.Do(req)
}

func (p *Provider) Chat(
	ctx context.Context,
	messages []Message,
	tools []ToolDefinition,
	model string,
	options map[string]any,
) (*LLMResponse, error) {
	if p.apiBase == "" {
		return nil, fmt.Errorf("API base not configured")
	}
	// Inline audio stays on Chat Completions: the Responses API has no audio
	// input part, and input_audio is a Chat Completions feature.
	if p.usesResponsesAPI() && !common.HasInlineAudio(messages) {
		return p.responsesChat(ctx, messages, tools, model, options)
	}

	requestBody := p.buildRequestBody(messages, tools, model, options)

	resp, err := p.sendChatRequest(ctx, requestBody, false, options)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		apiErr := common.HandleErrorResponse(resp, p.apiBase)
		_ = resp.Body.Close()
		if !p.shouldRetryWithoutReasoning(requestBody, model, apiErr) {
			return nil, apiErr
		}
		// Strict gateway: rebuild once without reasoning traces and controls.
		requestBody = p.buildRequestBodyWithReasoning(messages, tools, model, options, true)
		resp, err = p.sendChatRequest(ctx, requestBody, false, options)
		if err != nil {
			return nil, fmt.Errorf("failed to send request after reasoning-field rejection: %w", err)
		}
		if resp.StatusCode != http.StatusOK {
			retryErr := common.HandleErrorResponse(resp, p.apiBase)
			_ = resp.Body.Close()
			return nil, retryErr
		}
	}
	defer resp.Body.Close()

	return common.ReadAndParseResponse(resp, p.apiBase)
}

func (p *Provider) usesResponsesAPI() bool {
	u, err := url.Parse(strings.TrimSpace(p.apiBase))
	return p.providerName == "openai" && err == nil && u.Hostname() == "api.openai.com"
}

func (p *Provider) responsesRequestBody(
	messages []Message, tools []ToolDefinition, model string, options map[string]any,
) map[string]any {
	input, instructions := orc.TranslateMessages(messages)
	body := map[string]any{
		"model": model,
		"input": input,
		"store": false,
	}
	if instructions != "" {
		body["instructions"] = instructions
	}
	if nativeSearch := p.nativeSearchEnabled(options); len(tools) > 0 || nativeSearch {
		body["tools"] = orc.TranslateTools(tools, nativeSearch)
		body["tool_choice"] = "auto"
	}
	if maxTokens, ok := common.AsInt(options["max_tokens"]); ok {
		body["max_output_tokens"] = maxTokens
	}
	if temperature, ok := common.AsFloat(options["temperature"]); ok && !common.ModelDeprecatesTemperature(model) {
		body["temperature"] = temperature
	}
	if topP, ok := common.AsFloat(options["top_p"]); ok {
		body["top_p"] = topP
	}
	if cacheKey, ok := options["prompt_cache_key"].(string); ok && cacheKey != "" && supportsPromptCacheKey(p.apiBase) {
		body["prompt_cache_key"] = cacheKey
	}
	// "off" and "adaptive" send nothing, as on Chat Completions: effort "none" is
	// rejected by some reasoning models and `reasoning` by non-reasoning ones.
	if level, ok := normalizedThinkingLevel(options); ok && level != "off" && level != "adaptive" {
		body["reasoning"] = map[string]string{"effort": level}
	}
	maps.Copy(body, p.extraBody)
	return body
}

func (p *Provider) responsesChat(
	ctx context.Context, messages []Message, tools []ToolDefinition, model string, options map[string]any,
) (*LLMResponse, error) {
	body, err := json.Marshal(p.responsesRequestBody(messages, tools, model, options))
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.apiBase+"/responses", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	p.applyRequestHeaders(req, options)
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, common.HandleErrorResponse(resp, p.apiBase)
	}
	return orc.ParseResponseBody(resp.Body)
}

func (p *Provider) responsesStream(
	ctx context.Context, messages []Message, tools []ToolDefinition, model string,
	options map[string]any, onChunk func(StreamChunk),
) (*LLMResponse, error) {
	body := p.responsesRequestBody(messages, tools, model, options)
	body["stream"] = true
	jsonData, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.apiBase+"/responses", bytes.NewReader(jsonData))
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	p.applyRequestHeaders(req, options)
	streamClient := &http.Client{Transport: p.httpClient.Transport}
	resp, err := streamClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, common.HandleErrorResponse(resp, p.apiBase)
	}

	var result *orc.Response
	var textContent, reasoning strings.Builder
	scanner := bufio.NewScanner(withStreamingReadIdleTimeout(resp.Body, defaultStreamingReadIdleTimeout))
	scanner.Buffer(make([]byte, 4096), 10*1024*1024)
	var event, data string
	process := func() error {
		if data == "" {
			return nil
		}
		var payload struct {
			Type     string        `json:"type"`
			Delta    string        `json:"delta"`
			Message  string        `json:"message"` // "error" events carry it top-level
			Response *orc.Response `json:"response"`
		}
		if err := json.Unmarshal([]byte(data), &payload); err != nil {
			return fmt.Errorf("failed to decode Responses stream event: %w", err)
		}
		typ := payload.Type
		if typ == "" {
			typ = event
		}
		switch typ {
		case "response.output_text.delta":
			textContent.WriteString(payload.Delta)
			if onChunk != nil {
				onChunk(StreamChunk{Content: textContent.String()})
			}
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			reasoning.WriteString(payload.Delta)
			if onChunk != nil {
				onChunk(StreamChunk{ReasoningContent: reasoning.String()})
			}
		case "response.completed", "response.incomplete":
			if payload.Response != nil {
				result = payload.Response
			}
		case "response.failed":
			msg := ""
			if payload.Response != nil && payload.Response.Error != nil {
				msg = payload.Response.Error.Message
			}
			return fmt.Errorf("Responses API stream failed: %s", msg)
		case "error":
			return fmt.Errorf("Responses API stream error: %s", payload.Message)
		}
		return nil
	}
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			if data != "" {
				data += "\n"
			}
			data += strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		case line == "":
			if err := process(); err != nil {
				return nil, err
			}
			event, data = "", ""
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading Responses stream: %w", err)
	}
	if err := process(); err != nil {
		return nil, err
	}
	if result == nil {
		return nil, fmt.Errorf("Responses API stream ended without a completed response")
	}
	return orc.ParseResponseFromStruct(result), nil
}

func (p *Provider) applyRequestHeaders(req *http.Request, options map[string]any) {
	if p.userAgent != "" {
		req.Header.Set("User-Agent", p.userAgent)
	}
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	p.applyCustomHeaders(req, options)
}

// ChatStream implements streaming via OpenAI-compatible SSE (stream: true).
// onChunk receives the accumulated text so far on each text delta.
func (p *Provider) ChatStream(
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

func (p *Provider) ChatStreamEvents(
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
	if p.usesResponsesAPI() && !common.HasInlineAudio(messages) {
		return p.responsesStream(ctx, messages, tools, model, options, onChunk)
	}

	requestBody := p.buildRequestBody(messages, tools, model, options)
	requestBody["stream"] = true

	resp, err := p.sendChatRequest(ctx, requestBody, true, options)
	if err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		apiErr := common.HandleErrorResponse(resp, p.apiBase)
		_ = resp.Body.Close()
		if !p.shouldRetryWithoutReasoning(requestBody, model, apiErr) {
			return nil, apiErr
		}
		requestBody = p.buildRequestBodyWithReasoning(messages, tools, model, options, true)
		requestBody["stream"] = true
		resp, err = p.sendChatRequest(ctx, requestBody, true, options)
		if err != nil {
			return nil, fmt.Errorf("failed to send request after reasoning-field rejection: %w", err)
		}
		if resp.StatusCode != http.StatusOK {
			retryErr := common.HandleErrorResponse(resp, p.apiBase)
			_ = resp.Body.Close()
			return nil, retryErr
		}
	}
	defer resp.Body.Close()

	return parseStreamResponse(ctx, withStreamingReadIdleTimeout(resp.Body, defaultStreamingReadIdleTimeout), onChunk)
}

func withStreamingReadIdleTimeout(body io.ReadCloser, timeout time.Duration) io.ReadCloser {
	return common.WithStreamingReadIdleTimeout(body, timeout)
}

// parseStreamResponse parses an OpenAI-compatible SSE stream.
func parseStreamResponse(
	ctx context.Context,
	reader io.Reader,
	onChunk func(StreamChunk),
) (*LLMResponse, error) {
	var textContent strings.Builder
	var reasoningContent strings.Builder
	var reasoning strings.Builder
	var reasoningDetails []ReasoningDetail
	var finishReason string
	var usage *UsageInfo

	// Tool call assembly: OpenAI streams tool calls as incremental deltas
	type toolAccum struct {
		id               string
		name             string
		argsJSON         strings.Builder
		thoughtSignature string
	}
	activeTools := map[int]*toolAccum{}

	processEvent := func(data string) error {
		if strings.TrimSpace(data) == "" {
			return nil
		}
		if strings.TrimSpace(data) == "[DONE]" {
			return io.EOF
		}

		var chunk struct {
			Choices []struct {
				Delta struct {
					Content          string            `json:"content"`
					ReasoningContent string            `json:"reasoning_content"`
					Reasoning        string            `json:"reasoning"`
					ReasoningDetails []ReasoningDetail `json:"reasoning_details"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function *struct {
							Name             string `json:"name"`
							Arguments        string `json:"arguments"`
							ThoughtSignature string `json:"thought_signature"`
						} `json:"function"`
						ExtraContent *struct {
							Google *struct {
								ThoughtSignature string `json:"thought_signature"`
							} `json:"google"`
						} `json:"extra_content"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
			Usage *common.WireUsage `json:"usage"`
		}

		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return fmt.Errorf("failed to decode stream event: %w", err)
		}

		if chunk.Usage != nil {
			usage = chunk.Usage.Info()
		}

		if len(chunk.Choices) == 0 {
			return nil
		}

		choice := chunk.Choices[0]

		if choice.Delta.ReasoningContent != "" {
			reasoningContent.WriteString(choice.Delta.ReasoningContent)
			if onChunk != nil {
				onChunk(StreamChunk{ReasoningContent: reasoningContent.String()})
			}
		}
		if choice.Delta.Reasoning != "" {
			reasoning.WriteString(choice.Delta.Reasoning)
			if onChunk != nil {
				onChunk(StreamChunk{ReasoningContent: reasoning.String()})
			}
		}
		if len(choice.Delta.ReasoningDetails) > 0 {
			reasoningDetails = append(reasoningDetails, choice.Delta.ReasoningDetails...)
		}
		// Accumulate text content after reasoning so UIs can show thought first
		// when a provider sends both fields in the same event.
		if choice.Delta.Content != "" {
			textContent.WriteString(choice.Delta.Content)
			if onChunk != nil {
				onChunk(StreamChunk{Content: textContent.String()})
			}
		}

		// Accumulate tool call deltas
		for _, tc := range choice.Delta.ToolCalls {
			acc, ok := activeTools[tc.Index]
			if !ok {
				acc = &toolAccum{}
				activeTools[tc.Index] = acc
			}
			if tc.ID != "" {
				acc.id = tc.ID
			}
			if tc.Function != nil {
				if tc.Function.Name != "" {
					acc.name = tc.Function.Name
				}
				if tc.Function.Arguments != "" {
					acc.argsJSON.WriteString(tc.Function.Arguments)
				}
				if tc.Function.ThoughtSignature != "" {
					acc.thoughtSignature = tc.Function.ThoughtSignature
				}
			}
			if ec := tc.ExtraContent; ec != nil && ec.Google != nil {
				if ec.Google.ThoughtSignature != "" {
					acc.thoughtSignature = ec.Google.ThoughtSignature
				}
			}
		}

		if choice.FinishReason != nil {
			finishReason = *choice.FinishReason
		}

		return nil
	}

	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 1024*1024), 10*1024*1024) // 1MB initial, 10MB max
	var eventData strings.Builder
	for scanner.Scan() {
		// Check for context cancellation between chunks
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		line := scanner.Text()
		if line == "" {
			err := processEvent(eventData.String())
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, err
			}
			eventData.Reset()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}

		data := strings.TrimPrefix(line, "data:")
		data = strings.TrimPrefix(data, " ")
		if eventData.Len() > 0 {
			eventData.WriteByte('\n')
		}
		eventData.WriteString(data)
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("streaming read error: %w", err)
	}
	if eventData.Len() > 0 {
		err := processEvent(eventData.String())
		if err != nil && err != io.EOF {
			return nil, err
		}
	}

	// Assemble tool calls from accumulated deltas
	var toolCalls []ToolCall
	for i := 0; i < len(activeTools); i++ {
		acc, ok := activeTools[i]
		if !ok {
			continue
		}
		args := make(map[string]any)
		raw := acc.argsJSON.String()
		if raw != "" {
			if err := json.Unmarshal([]byte(raw), &args); err != nil {
				logger.WarnCF("openai_compat", "stream: failed to decode tool call arguments", map[string]any{
					"tool":  acc.name,
					"error": err.Error(),
				})
				args["raw"] = raw
			}
		}
		toolCall := ToolCall{
			ID:               acc.id,
			Name:             acc.name,
			Arguments:        args,
			ThoughtSignature: acc.thoughtSignature,
		}
		if acc.thoughtSignature != "" {
			toolCall.ExtraContent = &ExtraContent{
				Google: &GoogleExtra{ThoughtSignature: acc.thoughtSignature},
			}
		}
		toolCalls = append(toolCalls, toolCall)
	}

	if finishReason == "" {
		finishReason = "stop"
	}

	return &LLMResponse{
		Content:          textContent.String(),
		ReasoningContent: reasoningContent.String(),
		Reasoning:        reasoning.String(),
		ReasoningDetails: reasoningDetails,
		ToolCalls:        toolCalls,
		FinishReason:     finishReason,
		Usage:            usage,
	}, nil
}

func normalizeModel(model, apiBase string) string {
	before, after, ok := strings.Cut(model, "/")
	if !ok {
		return model
	}

	if strings.Contains(strings.ToLower(apiBase), "openrouter.ai") {
		return model
	}

	prefix := strings.ToLower(before)
	if _, ok := stripModelPrefixProviders[prefix]; ok {
		return after
	}

	return model
}

func buildToolsList(tools []ToolDefinition, nativeSearch bool) []any {
	result := make([]any, 0, len(tools)+1)
	for _, t := range tools {
		if nativeSearch && strings.EqualFold(t.Function.Name, "web_search") {
			continue
		}
		result = append(result, t)
	}
	if nativeSearch {
		result = append(result, map[string]any{"type": "web_search_preview"})
	}
	return result
}

func (p *Provider) GetDefaultModel() string { return "" }

// AcceptsFileMedia reports whether file media entries are streamed to the
// endpoint. That is the chat-completions path; the Responses API used for
// api.openai.com serializes media itself and needs data URLs.
func (p *Provider) AcceptsFileMedia() bool {
	return p != nil && !p.usesResponsesAPI()
}

func (p *Provider) SupportsNativeSearch() bool {
	return isNativeSearchHost(p.apiBase)
}

// isNativeOpenAIOrAzureEndpoint reports whether the given API base points to
// OpenAI's own API or an Azure OpenAI deployment.
func isNativeOpenAIOrAzureEndpoint(apiBase string) bool {
	u, err := url.Parse(apiBase)
	if err != nil {
		return false
	}
	host := u.Hostname()
	return host == "api.openai.com" || strings.HasSuffix(host, ".openai.azure.com")
}

func isNativeSearchHost(apiBase string) bool {
	return isNativeOpenAIOrAzureEndpoint(apiBase)
}

// supportsPromptCacheKey reports whether the given API base is known to
// support the prompt_cache_key request field. Currently only OpenAI's own
// API and Azure OpenAI support this. All other OpenAI-compatible providers
// (Mistral, Gemini, DeepSeek, Groq, etc.) reject unknown fields with 422 errors.
func supportsPromptCacheKey(apiBase string) bool {
	return isNativeOpenAIOrAzureEndpoint(apiBase)
}
