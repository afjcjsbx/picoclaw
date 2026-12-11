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

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/logger"
	anthropicmessages "github.com/sipeed/picoclaw/pkg/providers/anthropic_messages"
	"github.com/sipeed/picoclaw/pkg/providers/azure"
	"github.com/sipeed/picoclaw/pkg/providers/bedrock"
	cliprovider "github.com/sipeed/picoclaw/pkg/providers/cli"
	"github.com/sipeed/picoclaw/pkg/providers/common"
	"github.com/sipeed/picoclaw/pkg/providers/httpapi"
	oauthprovider "github.com/sipeed/picoclaw/pkg/providers/oauth"
	"github.com/sipeed/picoclaw/pkg/providers/openai_compat"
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
// It uses ExtractProtocol to resolve the provider profile, then dispatches on
// the profile's transport instead of a vendor-name switch.
// Returns the provider, the effective model ID from ExtractProtocol, and any error.
func CreateProviderFromConfig(cfg *config.ModelConfig) (LLMProvider, string, error) {
	if cfg == nil {
		return nil, "", fmt.Errorf("config is nil")
	}

	if cfg.Model == "" {
		return nil, "", fmt.Errorf("model is required")
	}

	protocol, modelID := ExtractProtocol(cfg)
	profile, ok := providerProfileForName(protocol)
	if !ok {
		return nil, "", fmt.Errorf("unknown protocol %q in model %q", protocol, cfg.Model)
	}

	authMethod := strings.ToLower(strings.TrimSpace(cfg.AuthMethod))
	userAgent := cfg.UserAgent
	if userAgent == "" {
		userAgent = fmt.Sprintf("PicoClaw/%s", config.Version)
	}

	provider, err := createProviderForProfile(cfg, profile, modelID, authMethod, userAgent)
	if err != nil {
		return nil, "", err
	}
	return finalizeProviderFromConfig(provider, modelID, cfg)
}

func createProviderForProfile(
	cfg *config.ModelConfig,
	profile ProviderProfile,
	modelID string,
	authMethod string,
	userAgent string,
) (LLMProvider, error) {
	switch profile.wireTransport() {
	case TransportOpenAIChat:
		return createOpenAICompatibleProvider(cfg, profile, authMethod, userAgent)

	case TransportAnthropicMessages:
		return createAnthropicMessagesProvider(cfg, profile, userAgent)

	case TransportGemini:
		return createGeminiProvider(cfg, profile, userAgent)

	case TransportAzure:
		return createAzureProvider(cfg, userAgent)

	case TransportBedrock:
		return createBedrockProvider(cfg)

	case TransportOpenCodeGo:
		return newOpenCodeGoProvider(cfg, modelID, userAgent)

	case TransportAntigravity:
		return oauthprovider.NewAntigravityProvider(), nil

	case TransportClaudeCLI:
		workspace := cfg.Workspace
		if workspace == "" {
			workspace = "."
		}
		return cliprovider.NewClaudeCliProvider(workspace), nil

	case TransportCodexCLI:
		workspace := cfg.Workspace
		if workspace == "" {
			workspace = "."
		}
		return cliprovider.NewCodexCliProvider(workspace), nil

	case TransportGitHubCopilot:
		apiBase := cfg.APIBase
		if apiBase == "" {
			apiBase = profile.DefaultAPIBase
		}
		connectMode := cfg.ConnectMode
		if connectMode == "" {
			connectMode = "grpc"
		}
		return cliprovider.NewGitHubCopilotProvider(apiBase, connectMode, modelID)

	default:
		return nil, fmt.Errorf("unknown protocol %q in model %q", profile.ID, cfg.Model)
	}
}

func createOpenAICompatibleProvider(
	cfg *config.ModelConfig,
	profile ProviderProfile,
	authMethod string,
	userAgent string,
) (LLMProvider, error) {
	// OAuth/token auth bypasses the API-key path.
	if authMethod == "oauth" || authMethod == "token" {
		switch profile.ID {
		case "openai":
			return createCodexAuthProvider()
		case "anthropic":
			return createClaudeAuthProvider()
		}
	}

	var apiBase string
	if profile.ID == "anthropic" {
		// The Anthropic OpenAI-compatible endpoint lives below /v1.
		apiBase = common.NormalizeBaseURL(cfg.APIBase, profile.DefaultAPIBase, true)
		if cfg.APIKey() == "" {
			return nil, fmt.Errorf("api_key is required for anthropic protocol (model: %s)", cfg.Model)
		}
	} else {
		apiBase = cfg.APIBase
		if apiBase == "" {
			apiBase = profile.DefaultAPIBase
		}
		if cfg.APIKey() == "" && requiresAPIKeyForEndpoint(profile, apiBase) {
			return nil, missingAPIKeyError(profile.ID, apiBase)
		}
	}

	extraBody := cfg.ExtraBody
	if profile.ID == "minimax" {
		// Minimax requires reasoning_split: true in the request body.
		if extraBody == nil {
			extraBody = make(map[string]any)
		}
		if _, ok := extraBody["reasoning_split"]; !ok {
			extraBody["reasoning_split"] = true
		}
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
		openai_compat.WithModelPrefixStripping(modelPrefixStrippingPrefixes),
	)
	provider.SetProviderName(profile.ID)
	return provider, nil
}

func createAnthropicMessagesProvider(
	cfg *config.ModelConfig,
	profile ProviderProfile,
	userAgent string,
) (LLMProvider, error) {
	apiBase := cfg.APIBase
	if apiBase == "" {
		apiBase = profile.DefaultAPIBase
	}
	if cfg.APIKey() == "" {
		return nil, fmt.Errorf("api_key is required for %q protocol (model: %s)", profile.ID, cfg.Model)
	}
	return anthropicmessages.NewProviderWithTimeout(
		cfg.APIKey(),
		apiBase,
		userAgent,
		cfg.RequestTimeout,
	), nil
}

func createGeminiProvider(
	cfg *config.ModelConfig,
	profile ProviderProfile,
	userAgent string,
) (LLMProvider, error) {
	apiBase := cfg.APIBase
	if apiBase == "" {
		apiBase = profile.DefaultAPIBase
	}
	if cfg.APIKey() == "" && requiresAPIKeyForEndpoint(profile, apiBase) {
		return nil, missingAPIKeyError(profile.ID, apiBase)
	}
	return httpapi.NewGeminiProvider(
		cfg.APIKey(),
		apiBase,
		cfg.Proxy,
		userAgent,
		cfg.RequestTimeout,
		cfg.ExtraBody,
		cfg.CustomHeaders,
	), nil
}

func createAzureProvider(cfg *config.ModelConfig, userAgent string) (LLMProvider, error) {
	// Azure OpenAI uses deployment-based URLs. Auth is Bearer token via api_key
	// when set; otherwise falls back to Entra ID (DefaultAzureCredential).
	if cfg.APIBase == "" {
		return nil, fmt.Errorf(
			"api_base is required for azure protocol (e.g., https://your-resource.openai.azure.com)",
		)
	}
	if cfg.APIKey() != "" {
		return azure.NewProviderWithTimeout(
			cfg.APIKey(),
			cfg.APIBase,
			cfg.Proxy,
			userAgent,
			cfg.RequestTimeout,
		), nil
	}
	return azure.NewProviderWithIdentityAndTimeout(
		cfg.APIBase,
		cfg.Proxy,
		userAgent,
		cfg.RequestTimeout,
	)
}

func createBedrockProvider(cfg *config.ModelConfig) (LLMProvider, error) {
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
		return nil, fmt.Errorf("creating bedrock provider: %w", err)
	}
	return provider, nil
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
	profile, ok := providerProfileForName(protocol)
	return ok && profile.EmptyAPIKeyAllowed
}

// requiresAPIKeyForEndpoint reports whether an empty api_key is invalid for the
// given endpoint. Providers that explicitly support keyless local endpoints
// (vllm, lmstudio, ollama, ...) keep working. For all others an empty key is
// only accepted when api_base points at a custom endpoint, which may be a
// keyless local proxy; the provider's official endpoint requires a key.
func requiresAPIKeyForEndpoint(profile ProviderProfile, apiBase string) bool {
	if profile.EmptyAPIKeyAllowed {
		return false
	}

	apiBase = strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if apiBase == "" {
		return true
	}

	defaultBase := strings.TrimRight(strings.TrimSpace(profile.DefaultAPIBase), "/")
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
	return isEmptyAPIKeyAllowed(protocol)
}

// IsHTTPAPIProtocol reports whether a provider uses an HTTP API base in the
// model configuration path. This excludes providers such as Bedrock, CLI
// bridges, and OAuth-only managed providers even if they do not require an
// explicit api_key field.
func IsHTTPAPIProtocol(protocol string) bool {
	profile, ok := providerProfileForName(protocol)
	return ok && profile.wireTransport().isHTTPAPI()
}

// DefaultAPIBaseForProtocol returns the configured default API base for a protocol.
// It returns empty string if the protocol has no default base.
func DefaultAPIBaseForProtocol(protocol string) string {
	return getDefaultAPIBase(protocol)
}

// getDefaultAPIBase returns the default API base URL for a given protocol.
func getDefaultAPIBase(protocol string) string {
	profile, ok := providerProfileForName(protocol)
	if !ok {
		return ""
	}
	return profile.DefaultAPIBase
}
