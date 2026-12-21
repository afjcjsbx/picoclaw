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
	if !protocolSupportsAudioInput(protocol, modelID, modelCfg.AuthMethod) {
		return false
	}

	if modalities := normalizeInputModalities(modelCfg.InputModalities); len(modalities) > 0 {
		return slices.Contains(modalities, "audio")
	}
	return common.ModelSupportsAudioInput(modelID)
}

// Containers each audio wire format accepts. OpenAI-style input_audio parts
// carry only wav and mp3; Gemini inline data also takes aac, ogg, flac and aiff.
// Anything else (Telegram's ogg/opus voice notes, browser webm recordings, m4a)
// has to be transcribed, since this process does no transcoding.
var (
	inputAudioMIMEs  = []string{"audio/mpeg", "audio/wav"}
	geminiAudioMIMEs = []string{"audio/mpeg", "audio/wav", "audio/aac", "audio/ogg", "audio/flac", "audio/aiff"}
)

// ModelAcceptsAudioMIME reports whether modelCfg can receive an audio clip of
// the given canonical MIME type inline, in addition to supporting audio input
// at all.
func ModelAcceptsAudioMIME(modelCfg *config.ModelConfig, mime string) bool {
	if !ModelSupportsAudioInput(modelCfg) {
		return false
	}
	protocol, modelID := ExtractProtocol(modelCfg)
	accepted := inputAudioMIMEs
	if NormalizeProvider(protocol) == "gemini" {
		accepted = geminiAudioMIMEs
	} else if NormalizeProvider(protocol) == "opencode-go" {
		if family, _ := opencodeGoRoute(modelID); family == opencodeGoGoogle {
			accepted = geminiAudioMIMEs
		}
	}
	return slices.Contains(accepted, strings.ToLower(strings.TrimSpace(mime)))
}

// protocolSupportsAudioInput reports whether the transport built for a model
// serializes inline audio. That is the Chat Completions input_audio part (or
// Gemini inline data): the OpenAI Responses API has no audio input part, which
// rules out Azure OpenAI and the OpenCode Go Responses routes, and OpenAI
// OAuth/token auth builds the Codex backend, which only speaks Responses.
func protocolSupportsAudioInput(protocol, modelID, authMethod string) bool {
	option, ok := modelProviderOptionForName(protocol)
	if !ok || !option.audioInput {
		return false
	}
	switch NormalizeProvider(protocol) {
	case "openai":
		authMethod = strings.ToLower(strings.TrimSpace(authMethod))
		return authMethod != "oauth" && authMethod != "token"
	case "opencode-go":
		family, _ := opencodeGoRoute(modelID)
		return family == opencodeGoChat || family == opencodeGoGoogle
	}
	return true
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
