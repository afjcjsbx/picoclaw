// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package providers

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	anthropicmessages "github.com/afjcjsbx/picoclaw/pkg/providers/anthropic_messages"
	"github.com/afjcjsbx/picoclaw/pkg/providers/azure"
	"github.com/afjcjsbx/picoclaw/pkg/providers/bedrock"
	cliprovider "github.com/afjcjsbx/picoclaw/pkg/providers/cli"
	"github.com/afjcjsbx/picoclaw/pkg/providers/common"
	"github.com/afjcjsbx/picoclaw/pkg/providers/httpapi"
	oauthprovider "github.com/afjcjsbx/picoclaw/pkg/providers/oauth"
	"github.com/afjcjsbx/picoclaw/pkg/providers/openai_compat"
)

// createClaudeAuthProvider creates a Claude provider using OAuth credentials from auth store.
func createClaudeAuthProvider() (LLMProvider, error) {
	cred, err := getCredential("anthropic")
	if err != nil {
		return nil, fmt.Errorf("loading auth credentials: %w", err)
	}
	if cred == nil {
		return nil, fmt.Errorf("no credentials for anthropic. Run: picoclaw auth login --provider anthropic")
	}
	tokenSource := func() (string, error) {
		c, err := getCredential("anthropic")
		if err != nil {
			return "", fmt.Errorf("loading auth credentials: %w", err)
		}
		if c == nil {
			return "", fmt.Errorf("no credentials for anthropic. Run: picoclaw auth login --provider anthropic")
		}
		return c.AccessToken, nil
	}
	return anthropicmessages.NewProviderWithOptions(
		"",
		"",
		"",
		0,
		anthropicmessages.WithTokenSource(tokenSource),
	), nil
}

// createCodexAuthProvider creates a Codex provider using OAuth credentials from auth store.
func createCodexAuthProvider() (LLMProvider, error) {
	cred, err := getCredential("openai")
	if err != nil {
		return nil, fmt.Errorf("loading auth credentials: %w", err)
	}
	if cred == nil {
		return nil, fmt.Errorf("no credentials for openai. Run: picoclaw auth login --provider openai")
	}
	return oauthprovider.NewCodexProviderWithTokenSource(
		cred.AccessToken,
		cred.AccountID,
		oauthprovider.CreateCodexTokenSource(),
	), nil
}

// ExtractProtocol extracts the effective protocol and model identifier from a
// model configuration.
//
// The explicit Provider field takes precedence. When Provider is empty, the
// protocol is inferred from Model. Plain model names default to "openai".
// Provider-prefixed models strip the first slash-separated segment from the
// returned model ID.
//
// The returned protocol is normalized to the provider's canonical spelling.
// Examples:
//   - Model "openai/gpt-4o" -> ("openai", "gpt-4o")
//   - Model "nvidia/z-ai/glm-5.1" -> ("nvidia", "z-ai/glm-5.1")
//   - Provider "nvidia", Model "z-ai/glm-5.1" -> ("nvidia", "z-ai/glm-5.1")
//   - Provider "openai", Model "openai/gpt-4o" -> ("openai", "openai/gpt-4o")
//   - Provider "opencode-go", Model "opencode-go/glm-5.3-flash" ->
//     ("opencode-go", "glm-5.3-flash")
//   - Model "gpt-4o" -> ("openai", "gpt-4o")
func ExtractProtocol(cfg *config.ModelConfig) (protocol, modelID string) {
	if cfg == nil {
		return "", ""
	}

	model := strings.TrimSpace(cfg.Model)
	if provider := strings.TrimSpace(cfg.Provider); provider != "" {
		protocol = NormalizeProvider(provider)
		return protocol, normalizeExplicitModelID(protocol, model)
	}
	return SplitModelProviderAndID(model, "openai")
}

// normalizeExplicitModelID keeps the documented "model is sent verbatim with
// an explicit provider" behavior for every provider except OpenCode Go. Its
// model IDs are flat and routing depends on the vendor prefix, so a repeated
// "opencode-go/" segment breaks both endpoint routing and upstream lookup.
func normalizeExplicitModelID(protocol, model string) string {
	if protocol != "opencode-go" {
		return model
	}
	return normalizeOpenCodeGoModelID(model)
}

// ResolveAPIBase returns the configured API base, or the protocol default when
// the model uses an HTTP-based provider family with a known default endpoint.
func ResolveAPIBase(cfg *config.ModelConfig) string {
	if cfg == nil {
		return ""
	}
	if apiBase := strings.TrimSpace(cfg.APIBase); apiBase != "" {
		return strings.TrimRight(apiBase, "/")
	}
	protocol, _ := ExtractProtocol(cfg)
	return strings.TrimRight(getDefaultAPIBase(protocol), "/")
}

// CreateProviderFromConfig creates a provider based on the ModelConfig.
// It uses ExtractProtocol to determine which provider to create.
// Supported protocol families include OpenAI-compatible prefixes (e.g., openai, openrouter, groq),
// Azure OpenAI, Amazon Bedrock, Anthropic (including messages), and various CLI/compatibility shims.
// See the switch on protocol in this function for the authoritative list.
// Returns the provider, the effective model ID from ExtractProtocol, and any error.
func CreateProviderFromConfig(cfg *config.ModelConfig) (LLMProvider, string, error) {
	if cfg == nil {
		return nil, "", fmt.Errorf("config is nil")
	}

	if cfg.Model == "" {
		return nil, "", fmt.Errorf("model is required")
	}

	protocol, modelID := ExtractProtocol(cfg)
	authMethod := strings.ToLower(strings.TrimSpace(cfg.AuthMethod))

	userAgent := cfg.UserAgent
	if userAgent == "" {
		userAgent = fmt.Sprintf("PicoClaw/%s", config.Version)
	}

	switch protocol {
	case "openai":
		// OpenAI with OAuth/token auth (Codex-style)
		if authMethod == "oauth" || authMethod == "token" {
			provider, err := createCodexAuthProvider()
			if err != nil {
				return nil, "", err
			}
			return finalizeProviderFromConfig(provider, modelID, cfg)
		}
		// OpenAI with API key
		apiBase := cfg.APIBase
		if apiBase == "" {
			apiBase = getDefaultAPIBase(protocol)
		}
		if cfg.APIKey() == "" && requiresAPIKeyForEndpoint(protocol, apiBase) {
			return nil, "", missingAPIKeyError(protocol, apiBase)
		}
		provider := openai_compat.NewProvider(
			cfg.APIKey(),
			apiBase,
			cfg.Proxy,
			openai_compat.WithMaxTokensField(cfg.MaxTokensField),
			openai_compat.WithUserAgent(userAgent),
			openai_compat.WithRequestTimeout(time.Duration(cfg.RequestTimeout)*time.Second),
			openai_compat.WithExtraBody(cfg.ExtraBody),
			openai_compat.WithCustomHeaders(cfg.CustomHeaders),
		)
		provider.SetProviderName(protocol)
		return finalizeProviderFromConfig(provider, modelID, cfg)

	case "azure":
		// Azure OpenAI uses deployment-based URLs. Auth is Bearer token via api_key
		// when set; otherwise falls back to Entra ID (DefaultAzureCredential).
		if cfg.APIBase == "" {
			return nil, "", fmt.Errorf(
				"api_base is required for azure protocol (e.g., https://your-resource.openai.azure.com)",
			)
		}
		if cfg.APIKey() != "" {
			return finalizeProviderFromConfig(azure.NewProviderWithTimeout(
				cfg.APIKey(),
				cfg.APIBase,
				cfg.Proxy,
				userAgent,
				cfg.RequestTimeout,
			), modelID, cfg)
		}
		provider, err := azure.NewProviderWithIdentityAndTimeout(
			cfg.APIBase,
			cfg.Proxy,
			userAgent,
			cfg.RequestTimeout,
		)
		if err != nil {
			return nil, "", err
		}
		return finalizeProviderFromConfig(provider, modelID, cfg)

	case "bedrock":
		// AWS Bedrock uses AWS SDK credentials (env vars, profiles, IAM roles, etc.)
		// api_base can be:
		//   - A full endpoint URL: https://bedrock-runtime.us-east-1.amazonaws.com
		//   - A region name: us-east-1 (AWS SDK resolves endpoint automatically)
		var opts []bedrock.Option
		if cfg.APIBase != "" {
			if !strings.Contains(cfg.APIBase, "://") {
				// Treat as region: let AWS SDK resolve the correct endpoint
				// (supports all AWS partitions: aws, aws-cn, aws-us-gov, etc.)
				opts = append(opts, bedrock.WithRegion(cfg.APIBase))
			} else {
				// Full endpoint URL provided (for custom endpoints or testing)
				opts = append(opts, bedrock.WithBaseEndpoint(cfg.APIBase))
			}
		}
		// Use a separate timeout for AWS config loading (credential resolution can block)
		initTimeout := 30 * time.Second
		if cfg.RequestTimeout > 0 {
			reqTimeout := time.Duration(cfg.RequestTimeout) * time.Second
			// Set request timeout for API calls
			opts = append(opts, bedrock.WithRequestTimeout(reqTimeout))
			// Ensure init timeout is at least as large as request timeout
			if reqTimeout > initTimeout {
				initTimeout = reqTimeout
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), initTimeout)
		defer cancel()
		// Note: AWS_PROFILE env var is automatically used by AWS SDK
		provider, err := bedrock.NewProvider(ctx, opts...)
		if err != nil {
			return nil, "", fmt.Errorf("creating bedrock provider: %w", err)
		}
		return finalizeProviderFromConfig(provider, modelID, cfg)

	case "litellm", "lmstudio", "gpt4free", "openrouter", "groq", "zhipu", "nvidia", "venice",
		"nearai", "ollama", "moonshot", "shengsuanyun", "siliconflow", "deepseek", "cerebras",
		"vivgrid", "volcengine", "vllm", "qwen-portal", "qwen-intl", "qwen-us", "mistral",
		"avian", "longcat", "modelscope", "novita", "byteplus", "alibaba-coding", "zai", "mimo":
		// All other OpenAI-compatible HTTP providers
		apiBase := cfg.APIBase
		if apiBase == "" {
			apiBase = getDefaultAPIBase(protocol)
		}
		if cfg.APIKey() == "" && requiresAPIKeyForEndpoint(protocol, apiBase) {
			return nil, "", missingAPIKeyError(protocol, apiBase)
		}
		provider := openai_compat.NewProvider(
			cfg.APIKey(),
			apiBase,
			cfg.Proxy,
			openai_compat.WithMaxTokensField(cfg.MaxTokensField),
			openai_compat.WithUserAgent(userAgent),
			openai_compat.WithRequestTimeout(time.Duration(cfg.RequestTimeout)*time.Second),
			openai_compat.WithExtraBody(cfg.ExtraBody),
			openai_compat.WithCustomHeaders(cfg.CustomHeaders),
		)
		provider.SetProviderName(protocol)
		return finalizeProviderFromConfig(provider, modelID, cfg)

	case "opencode-go":
		provider, err := newOpenCodeGoProvider(cfg, modelID, userAgent)
		if err != nil {
			return nil, "", err
		}
		return finalizeProviderFromConfig(provider, modelID, cfg)

	case "gemini":
		apiBase := cfg.APIBase
		if apiBase == "" {
			apiBase = getDefaultAPIBase(protocol)
		}
		if cfg.APIKey() == "" && requiresAPIKeyForEndpoint(protocol, apiBase) {
			return nil, "", missingAPIKeyError(protocol, apiBase)
		}
		return finalizeProviderFromConfig(httpapi.NewGeminiProvider(
			cfg.APIKey(),
			apiBase,
			cfg.Proxy,
			userAgent,
			cfg.RequestTimeout,
			cfg.ExtraBody,
			cfg.CustomHeaders,
		), modelID, cfg)

	case "minimax":
		// Minimax requires reasoning_split: true in the request body
		apiBase := cfg.APIBase
		if apiBase == "" {
			apiBase = getDefaultAPIBase(protocol)
		}
		if cfg.APIKey() == "" && requiresAPIKeyForEndpoint(protocol, apiBase) {
			return nil, "", missingAPIKeyError(protocol, apiBase)
		}
		extraBody := cfg.ExtraBody
		if extraBody == nil {
			extraBody = make(map[string]any)
		}
		if _, ok := extraBody["reasoning_split"]; !ok {
			extraBody["reasoning_split"] = true
		}
		provider := openai_compat.NewProvider(
			cfg.APIKey(),
			apiBase,
			cfg.Proxy,
			openai_compat.WithMaxTokensField(cfg.MaxTokensField),
			openai_compat.WithUserAgent(userAgent),
			openai_compat.WithRequestTimeout(time.Duration(cfg.RequestTimeout)*time.Second),
			openai_compat.WithExtraBody(extraBody),
			openai_compat.WithCustomHeaders(cfg.CustomHeaders),
		)
		provider.SetProviderName(protocol)
		return finalizeProviderFromConfig(provider, modelID, cfg)

	case "anthropic":
		if authMethod == "oauth" || authMethod == "token" {
			// Use OAuth credentials from auth store
			provider, err := createClaudeAuthProvider()
			if err != nil {
				return nil, "", err
			}
			return finalizeProviderFromConfig(provider, modelID, cfg)
		}
		// Use API key with HTTP API
		apiBase := common.NormalizeBaseURL(cfg.APIBase, "https://api.anthropic.com/v1", true)
		if cfg.APIKey() == "" {
			return nil, "", fmt.Errorf("api_key is required for anthropic protocol (model: %s)", cfg.Model)
		}
		provider := openai_compat.NewProvider(
			cfg.APIKey(),
			apiBase,
			cfg.Proxy,
			openai_compat.WithMaxTokensField(cfg.MaxTokensField),
			openai_compat.WithUserAgent(userAgent),
			openai_compat.WithRequestTimeout(time.Duration(cfg.RequestTimeout)*time.Second),
			openai_compat.WithExtraBody(cfg.ExtraBody),
			openai_compat.WithCustomHeaders(cfg.CustomHeaders),
		)
		provider.SetProviderName(protocol)
		return finalizeProviderFromConfig(provider, modelID, cfg)

	case "anthropic-messages":
		// Anthropic Messages API with native format (HTTP-based, no SDK)
		apiBase := cfg.APIBase
		if apiBase == "" {
			apiBase = "https://api.anthropic.com/v1"
		}
		if cfg.APIKey() == "" {
			return nil, "", fmt.Errorf("api_key is required for anthropic-messages protocol (model: %s)", cfg.Model)
		}
		return finalizeProviderFromConfig(anthropicmessages.NewProviderWithTimeout(
			cfg.APIKey(),
			apiBase,
			userAgent,
			cfg.RequestTimeout,
		), modelID, cfg)

	case "alibaba-coding-anthropic":
		// Alibaba Coding Plan with Anthropic-compatible API
		apiBase := cfg.APIBase
		if apiBase == "" {
			apiBase = getDefaultAPIBase(protocol)
		}
		if cfg.APIKey() == "" {
			return nil, "", fmt.Errorf("api_key is required for %q protocol (model: %s)", protocol, cfg.Model)
		}
		return finalizeProviderFromConfig(anthropicmessages.NewProviderWithTimeout(
			cfg.APIKey(),
			apiBase,
			userAgent,
			cfg.RequestTimeout,
		), modelID, cfg)

	case "antigravity":
		return finalizeProviderFromConfig(oauthprovider.NewAntigravityProvider(), modelID, cfg)

	case "claude-cli":
		workspace := cfg.Workspace
		if workspace == "" {
			workspace = "."
		}
		return finalizeProviderFromConfig(cliprovider.NewClaudeCliProvider(workspace), modelID, cfg)

	case "codex-cli":
		workspace := cfg.Workspace
		if workspace == "" {
			workspace = "."
		}
		return finalizeProviderFromConfig(cliprovider.NewCodexCliProvider(workspace), modelID, cfg)

	case "github-copilot":
		apiBase := cfg.APIBase
		if apiBase == "" {
			apiBase = "localhost:4321"
		}
		connectMode := cfg.ConnectMode
		if connectMode == "" {
			connectMode = "grpc"
		}
		provider, err := cliprovider.NewGitHubCopilotProvider(apiBase, connectMode, modelID)
		if err != nil {
			return nil, "", err
		}
		return finalizeProviderFromConfig(provider, modelID, cfg)

	default:
		return nil, "", fmt.Errorf("unknown protocol %q in model %q", protocol, cfg.Model)
	}
}

func finalizeProviderFromConfig(
	provider LLMProvider,
	modelID string,
	cfg *config.ModelConfig,
) (LLMProvider, string, error) {
	// Models can opt into a per-conversation session header. Providers that
	// support the generic session-key header implement this setter.
	if cfg != nil && strings.TrimSpace(cfg.SessionHeader) != "" {
		switch setter := provider.(type) {
		case interface{ SetSessionHeader(name, fallback string) }:
			// Background calls (summaries, subagents, ...) have no session_key.
			// They still need a stable value, otherwise session-aware relays
			// reject the request with a missing session ID.
			fallback := "picoclaw-" + strings.TrimSpace(cfg.ModelName)
			if fallback == "picoclaw-" {
				fallback = "picoclaw"
			}
			setter.SetSessionHeader(cfg.SessionHeader, fallback)
		default:
			logger.WarnCF("providers", "session_header ignored: provider does not support it", map[string]any{
				"model":          cfg.ModelName,
				"provider":       cfg.Provider,
				"session_header": cfg.SessionHeader,
			})
		}
	}
	// Some gateways multiplex model families under one provider name. Record
	// the upstream model so provider-level reasoning decisions can follow the
	// model family (DeepSeek V4 on OpenCode Go) instead of the gateway name.
	if setter, ok := provider.(interface{ SetReasoningReplayModel(model string) }); ok {
		setter.SetReasoningReplayModel(modelID)
	}
	// OpenRouter supports provider routing preferences on OpenAI-compatible
	// chat completions. Providers without this setter ignore the setting.
	if cfg != nil && strings.TrimSpace(cfg.ProviderSort) != "" {
		if setter, ok := provider.(interface{ SetProviderSort(providerSort string) }); ok {
			setter.SetProviderSort(cfg.ProviderSort)
		}
	}
	wrapped, err := wrapProviderWithToolSchemaTransform(provider, cfg.ToolSchemaTransform)
	if err != nil {
		return nil, "", err
	}
	return wrapped, modelID, nil
}

func isEmptyAPIKeyAllowed(protocol string) bool {
	option, ok := modelProviderOptionForName(protocol)
	return ok && option.EmptyAPIKeyAllowed
}

// requiresAPIKeyForEndpoint reports whether an empty api_key is invalid for the
// given endpoint. Providers that explicitly support keyless local endpoints
// (vllm, lmstudio, ollama, ...) keep working. For all others an empty key is
// only accepted when api_base points at a custom endpoint, which may be a
// keyless local proxy; the provider's official endpoint requires a key.
func requiresAPIKeyForEndpoint(protocol, apiBase string) bool {
	if isEmptyAPIKeyAllowed(protocol) {
		return false
	}

	apiBase = strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if apiBase == "" {
		return true
	}

	defaultBase := strings.TrimRight(strings.TrimSpace(getDefaultAPIBase(protocol)), "/")
	if defaultBase == "" {
		return false
	}
	return strings.EqualFold(apiBase, defaultBase)
}

func missingAPIKeyError(protocol, apiBase string) error {
	if apiBase == "" {
		return fmt.Errorf("api_key is required for HTTP-based protocol %q", protocol)
	}
	return fmt.Errorf(
		"api_key is required for protocol %q when using its official endpoint %s; "+
			"set api_keys or use a keyless custom api_base",
		protocol, apiBase,
	)
}

// IsEmptyAPIKeyAllowedForProtocol reports whether a protocol allows requests
// without api_key when using its default local endpoint.
func IsEmptyAPIKeyAllowedForProtocol(protocol string) bool {
	protocol = strings.ToLower(strings.TrimSpace(protocol))
	return isEmptyAPIKeyAllowed(protocol)
}

// IsHTTPAPIProtocol reports whether a provider uses an HTTP API base in the
// model configuration path. This excludes providers such as Bedrock, CLI
// bridges, and OAuth-only managed providers even if they do not require an
// explicit api_key field.
func IsHTTPAPIProtocol(protocol string) bool {
	protocol = NormalizeProvider(protocol)
	option, ok := modelProviderOptionsByName[protocol]
	return ok && option.httpAPI
}

// DefaultAPIBaseForProtocol returns the configured default API base for a protocol.
// It returns empty string if the protocol has no default base.
func DefaultAPIBaseForProtocol(protocol string) string {
	protocol = strings.ToLower(strings.TrimSpace(protocol))
	return getDefaultAPIBase(protocol)
}

// getDefaultAPIBase returns the default API base URL for a given protocol.
func getDefaultAPIBase(protocol string) string {
	option, ok := modelProviderOptionForName(protocol)
	if !ok {
		return ""
	}
	return option.DefaultAPIBase
}
