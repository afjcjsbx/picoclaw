// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package providers

import (
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers/common"
)

// openAICompatibleAudioInputProtocols lists the protocols whose provider is
// built on the OpenAI-compatible chat-completions wire format and can carry
// inline audio content parts. Anthropic, Bedrock, CLI, and managed OAuth
// providers are intentionally not part of this set because their transports
// do not serialize audio media.
var openAICompatibleAudioInputProtocols = map[string]struct{}{
	"litellm":        {},
	"lmstudio":       {},
	"gpt4free":       {},
	"openrouter":     {},
	"groq":           {},
	"zhipu":          {},
	"nvidia":         {},
	"venice":         {},
	"nearai":         {},
	"ollama":         {},
	"moonshot":       {},
	"shengsuanyun":   {},
	"siliconflow":    {},
	"deepseek":       {},
	"cerebras":       {},
	"vivgrid":        {},
	"volcengine":     {},
	"vllm":           {},
	"qwen-portal":    {},
	"qwen-intl":      {},
	"qwen-us":        {},
	"mistral":        {},
	"avian":          {},
	"minimax":        {},
	"longcat":        {},
	"modelscope":     {},
	"novita":         {},
	"byteplus":       {},
	"alibaba-coding": {},
	"zai":            {},
	"mimo":           {},
}

// ModelSupportsAudioInput reports whether modelCfg can receive audio content
// natively. A model must both declare audio input and use a provider transport
// that can serialize it. An explicit input_modalities list on the model entry
// is authoritative; otherwise known audio-capable model families are detected
// from the model identifier.
func ModelSupportsAudioInput(modelCfg *config.ModelConfig) bool {
	if modelCfg == nil {
		return false
	}

	protocol, modelID := ExtractProtocol(modelCfg)
	if !protocolSupportsAudioInput(protocol, modelID) {
		return false
	}

	if modalities := normalizeInputModalities(modelCfg.InputModalities); len(modalities) > 0 {
		return containsInputModality(modalities, "audio")
	}
	return common.ModelSupportsAudioInput(modelID)
}

func protocolSupportsAudioInput(protocol, modelID string) bool {
	protocol = NormalizeProvider(protocol)
	switch protocol {
	case "openai", "azure", "gemini":
		return true
	case "opencode-go":
		family, _ := opencodeGoRoute(modelID)
		return family == opencodeGoChat || family == opencodeGoResponses || family == opencodeGoGoogle
	}
	_, ok := openAICompatibleAudioInputProtocols[protocol]
	return ok
}

func normalizeInputModalities(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, raw := range values {
		modality := strings.ToLower(strings.TrimSpace(raw))
		if modality == "" {
			continue
		}
		if _, exists := seen[modality]; exists {
			continue
		}
		seen[modality] = struct{}{}
		out = append(out, modality)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func containsInputModality(modalities []string, want string) bool {
	for _, modality := range modalities {
		if modality == want {
			return true
		}
	}
	return false
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
