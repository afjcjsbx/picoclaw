// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package providers

// Transport identifies the wire protocol or integration a provider profile
// uses. Vendor-specific metadata stays in providerProfilesByName; the factory
// switches on Transport, not on vendor names.
type Transport string

const (
	// TransportOpenAIChat is the OpenAI Chat Completions wire format. Most
	// OpenAI-compatible vendors use it. The native OpenAI profile selects the
	// Responses API internally when its base URL is api.openai.com.
	TransportOpenAIChat Transport = "openai-chat-completions"
	// TransportAnthropicMessages is the native Anthropic Messages API.
	TransportAnthropicMessages Transport = "anthropic-messages"
	// TransportGemini is the native Google Gemini generateContent API.
	TransportGemini Transport = "gemini-generate-content"
	// TransportAzure is the Azure OpenAI Responses deployment API.
	TransportAzure Transport = "azure-responses"
	// TransportBedrock is the AWS Bedrock Converse API.
	TransportBedrock Transport = "bedrock-converse"
	// TransportOpenCodeGo multiplexes models across several wire protocols.
	TransportOpenCodeGo Transport = "opencode-go"
	// TransportClaudeCLI runs the local Claude CLI.
	TransportClaudeCLI Transport = "claude-cli"
	// TransportCodexCLI runs the local Codex CLI.
	TransportCodexCLI Transport = "codex-cli"
	// TransportGitHubCopilot talks to a local GitHub Copilot gRPC server.
	TransportGitHubCopilot Transport = "github-copilot-rpc"
	// TransportAntigravity uses Google OAuth and the Cloud Code Assist API.
	TransportAntigravity Transport = "antigravity-oauth"
	// TransportASR is a non-chat HTTP integration (currently ElevenLabs ASR).
	TransportASR Transport = "asr-only"
)

// isHTTPAPI reports whether model configuration treats the transport as
// HTTP-based for API-base and API-key selection. Cloud SDK, CLI, and OAuth
// transports keep their own credential rules.
func (t Transport) isHTTPAPI() bool {
	switch t {
	case TransportOpenAIChat,
		TransportAnthropicMessages,
		TransportGemini,
		TransportAzure,
		TransportOpenCodeGo,
		TransportASR:
		return true
	default:
		return false
	}
}

// wireTransport returns the transport recorded on the profile. Profiles always
// set it explicitly; the fallback keeps zero-value constructed profiles safe.
func (p ProviderProfile) wireTransport() Transport {
	if p.transport == "" {
		return TransportOpenAIChat
	}
	return p.transport
}

func (p ProviderProfile) stripsModelPrefix() bool {
	return p.stripModelPrefix
}

// modelPrefixStrippingPrefixes is the set of model-ID prefixes that
// OpenAI-compatible providers remove before sending the model upstream. It is
// derived from the profile table so vendor metadata has one source of truth.
var modelPrefixStrippingPrefixes = buildModelPrefixStrippingPrefixes()

func buildModelPrefixStrippingPrefixes() map[string]struct{} {
	prefixes := make(map[string]struct{})
	for id, profile := range providerProfilesByName {
		if profile.stripsModelPrefix() {
			prefixes[id] = struct{}{}
		}
	}
	// Legacy compatibility: "google" was stripped before the profile table
	// owned the set. Gemini itself uses TransportGemini, but an OpenAI-compatible
	// call with a google/ model prefix kept the old stripping behavior.
	prefixes["google"] = struct{}{}
	return prefixes
}
