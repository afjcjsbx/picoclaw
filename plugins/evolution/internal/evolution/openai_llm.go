package evolution

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"

	logger "github.com/afjcjsbx/picoclaw/plugins/evolution/internal/plog"
)

const (
	defaultLLMTimeout     = 45 * time.Second
	maxLLMResponseBytes   = 2 << 20
	openAIChatCompletions = "/chat/completions"
)

// OpenAICompatibleLLM is a tiny stdlib-only client for OpenAI-compatible
// /chat/completions endpoints (OpenAI, OpenRouter, Groq, vLLM, llama.cpp,
// Ollama's OpenAI compatibility layer, and similar servers).
type OpenAICompatibleLLM struct {
	baseURL string
	apiKey  string
	model   string
	headers map[string]string
	client  *http.Client
}

func NewOpenAICompatibleLLM(cfg LLMConfig) (*OpenAICompatibleLLM, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		return nil, fmt.Errorf("llm_base_url is required")
	}
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		return nil, fmt.Errorf("llm_base_url must start with http:// or https://")
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		return nil, fmt.Errorf("llm_model is required")
	}
	apiKey, err := resolveLLMAPIKey(cfg)
	if err != nil {
		return nil, err
	}
	if len(apiKey) > 8<<10 || (apiKey != "" && !httpguts.ValidHeaderFieldValue("Bearer "+apiKey)) {
		return nil, fmt.Errorf("llm_api_key contains invalid header characters")
	}
	if cfg.HeaderErr != "" {
		return nil, fmt.Errorf("%s", cfg.HeaderErr)
	}
	headers := make(map[string]string, len(cfg.Headers)+2)
	for key, value := range cfg.Headers {
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if !httpguts.ValidHeaderFieldName(key) {
			return nil, fmt.Errorf("llm_headers contains an invalid header name %q", key)
		}
		if !httpguts.ValidHeaderFieldValue(value) {
			return nil, fmt.Errorf("llm_headers contains an invalid value for %q", key)
		}
		headers[key] = value
	}
	if !hasHeader(headers, "User-Agent") {
		headers["User-Agent"] = "picoclaw-evolution/0.1"
	}
	// OpenCode Go routes requests by conversation and rejects requests without
	// this header. Set a stable fallback so an explicitly configured OpenCode
	// Go endpoint works without extra configuration.
	if isOpenCodeGoBaseURL(baseURL) && !hasHeader(headers, "x-opencode-session") {
		headers["x-opencode-session"] = "picoclaw-evolution"
	}
	timeout := defaultLLMTimeout
	if cfg.Timeout > 0 {
		timeout = time.Duration(cfg.Timeout) * time.Second
	}
	return &OpenAICompatibleLLM{
		baseURL: baseURL,
		apiKey:  apiKey,
		model:   model,
		headers: headers,
		client: &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				Proxy:               http.ProxyFromEnvironment,
				MaxIdleConns:        1,
				MaxIdleConnsPerHost: 1,
				IdleConnTimeout:     90 * time.Second,
			},
		},
	}, nil
}

func resolveLLMAPIKey(cfg LLMConfig) (string, error) {
	if key := strings.TrimSpace(cfg.APIKey); key != "" {
		return key, nil
	}
	if strings.TrimSpace(cfg.APIKeyFile) == "" {
		return "", nil
	}
	data, err := readPluginDataSecret(cfg.APIKeyFile)
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		return "", fmt.Errorf("llm_api_key_file is empty")
	}
	return key, nil
}

func readPluginDataSecret(name string) ([]byte, error) {
	base := strings.TrimSpace(os.Getenv("PLUGIN_DATA"))
	if base == "" {
		return nil, fmt.Errorf("llm_api_key_file requires PLUGIN_DATA")
	}
	base, err := filepath.Abs(base)
	if err != nil {
		return nil, err
	}
	base, err = filepath.EvalSymlinks(base)
	if err != nil {
		return nil, fmt.Errorf("resolve PLUGIN_DATA: %w", err)
	}
	path := strings.ReplaceAll(strings.TrimSpace(name), "${PLUGIN_DATA}", base)
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("resolve llm_api_key_file: %w", err)
	}
	rel, err := filepath.Rel(base, resolved)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("llm_api_key_file must stay inside PLUGIN_DATA")
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("llm_api_key_file must not be group/world readable")
	}
	if info.Size() > 64<<10 {
		return nil, fmt.Errorf("llm_api_key_file is too large")
	}
	return os.ReadFile(resolved)
}

func hasHeader(headers map[string]string, name string) bool {
	for key := range headers {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

func isOpenCodeGoBaseURL(baseURL string) bool {
	lower := strings.ToLower(baseURL)
	return strings.Contains(lower, "opencode.ai/inference/go") ||
		strings.Contains(lower, "opencode.ai/inference/go/")
}

func (c *OpenAICompatibleLLM) GetDefaultModel() string {
	if c == nil {
		return ""
	}
	return c.model
}

type openAIChatRequest struct {
	Model       string    `json:"model"`
	Messages    []Message `json:"messages"`
	Temperature float64   `json:"temperature"`
	Stream      bool      `json:"stream"`
}

type openAIChatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (c *OpenAICompatibleLLM) Chat(
	ctx context.Context,
	messages []Message,
	model string,
	temperature float64,
) (string, error) {
	content, err := c.chat(ctx, messages, model, temperature)
	if err != nil {
		// The runtime falls back to heuristics on every error. Keep the reason
		// visible instead of silently producing lower-quality drafts.
		logger.WarnCF("evolution", "LLM request failed; using heuristic fallback", map[string]any{
			"model": strings.TrimSpace(model),
			"error": err.Error(),
		})
	}
	return content, err
}

func (c *OpenAICompatibleLLM) chat(
	ctx context.Context,
	messages []Message,
	model string,
	temperature float64,
) (string, error) {
	if c == nil {
		return "", fmt.Errorf("llm is not configured")
	}
	if strings.TrimSpace(model) == "" {
		model = c.model
	}
	body, err := json.Marshal(openAIChatRequest{
		Model:       model,
		Messages:    messages,
		Temperature: temperature,
		Stream:      false,
	})
	if err != nil {
		return "", err
	}

	url := c.baseURL
	if !strings.HasSuffix(url, openAIChatCompletions) {
		url += openAIChatCompletions
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	for key, value := range c.headers {
		req.Header.Set(key, value)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxLLMResponseBytes))
	if err != nil {
		return "", err
	}
	var decoded openAIChatResponse
	if err := json.Unmarshal(payload, &decoded); err != nil {
		return "", fmt.Errorf("decode llm response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		message := strings.TrimSpace(string(payload))
		if decoded.Error != nil && decoded.Error.Message != "" {
			message = decoded.Error.Message
		}
		if len(message) > 500 {
			message = message[:500]
		}
		return "", fmt.Errorf("llm request failed: status %d: %s", resp.StatusCode, message)
	}
	if decoded.Error != nil && decoded.Error.Message != "" {
		return "", fmt.Errorf("llm error: %s", decoded.Error.Message)
	}
	if len(decoded.Choices) == 0 {
		return "", fmt.Errorf("llm returned no choices")
	}
	return strings.TrimSpace(decoded.Choices[0].Message.Content), nil
}
