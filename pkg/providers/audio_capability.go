// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package providers

import (
	"slices"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers/common"
)

// openAICompatibleAudioInputProtocols lists the OpenAI-compatible protocols
// that forward an OpenAI-style input_audio {data, format} content part to the
// model. Most OpenAI-compatible backends reject audio parts outright, and some
// use another shape (Mistral/Voxtral takes input_audio as a bare base64
// string), so a protocol belongs here only when the wire shape is verified.
// Anthropic, Bedrock, CLI, and managed OAuth providers do not serialize audio.
var openAICompatibleAudioInputProtocols = map[string]struct{}{
	"litellm":    {},
	"openrouter": {},
	"vllm":       {},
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
		return slices.Contains(modalities, "audio")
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
