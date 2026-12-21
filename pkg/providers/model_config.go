package providers

import (
	"slices"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// ElevenLabsTranscriptionModelID is the only ElevenLabs model PicoClaw uses
// for audio transcription.
const ElevenLabsTranscriptionModelID = "scribe_v1"

// NormalizeStoredModelConfig canonicalizes a persisted model entry in place.
// It returns true when a field changed. The normalization is idempotent and is
// applied in memory after loading a config so legacy provider/model shapes
// round-trip through the current API without rewriting the file.
func NormalizeStoredModelConfig(mc *config.ModelConfig, defaultProvider string) bool {
	if mc == nil {
		return false
	}

	changed := false
	modelName := strings.TrimSpace(mc.ModelName)
	if modelName != mc.ModelName {
		mc.ModelName = modelName
		changed = true
	}
	model := strings.TrimSpace(mc.Model)
	if model != mc.Model {
		mc.Model = model
		changed = true
	}
	provider := strings.TrimSpace(mc.Provider)
	if provider != mc.Provider {
		mc.Provider = provider
		changed = true
	}
	authMethod := strings.ToLower(strings.TrimSpace(mc.AuthMethod))
	if authMethod != mc.AuthMethod {
		mc.AuthMethod = authMethod
		changed = true
	}
	providerSort := strings.ToLower(strings.TrimSpace(mc.ProviderSort))
	if providerSort != mc.ProviderSort {
		mc.ProviderSort = providerSort
		changed = true
	}
	if normalized := normalizeInputModalities(mc.InputModalities); !slices.Equal(normalized, mc.InputModalities) {
		mc.InputModalities = normalized
		changed = true
	}

	if provider != "" {
		normalizedProvider := NormalizeProvider(provider)
		if IsSupportedModelProvider(normalizedProvider) && normalizedProvider != provider {
			mc.Provider = normalizedProvider
			changed = true
		}
		if mc.Provider == "elevenlabs" {
			if _, strippedModel, found := strings.Cut(model, "/"); found &&
				NormalizeProvider(strings.TrimSpace(provider)) == "elevenlabs" {
				strippedModel = strings.TrimSpace(strippedModel)
				if strippedModel != "" && strippedModel != mc.Model {
					mc.Model = strippedModel
					changed = true
				}
			}
			if strings.TrimSpace(mc.Model) != ElevenLabsTranscriptionModelID {
				mc.Model = ElevenLabsTranscriptionModelID
				changed = true
			}
		}
		return changed
	}

	effectiveProvider, modelID := SplitModelProviderAndID(model, defaultProvider)
	if effectiveProvider == "" {
		return changed
	}
	if mc.Provider != effectiveProvider {
		mc.Provider = effectiveProvider
		changed = true
	}
	if mc.Model != modelID {
		mc.Model = modelID
		changed = true
	}
	return changed
}

// NormalizeIncomingModelConfig canonicalizes a model entry received from an
// API or config editor before validation and persistence.
func NormalizeIncomingModelConfig(mc *config.ModelConfig, defaultProvider string) {
	if mc == nil {
		return
	}

	mc.ModelName = strings.TrimSpace(mc.ModelName)
	mc.Model = strings.TrimSpace(mc.Model)
	mc.Provider = strings.TrimSpace(mc.Provider)
	mc.AuthMethod = strings.ToLower(strings.TrimSpace(mc.AuthMethod))
	mc.ProviderSort = strings.ToLower(strings.TrimSpace(mc.ProviderSort))
	mc.InputModalities = normalizeInputModalities(mc.InputModalities)
	if mc.Provider == "" {
		mc.Provider, mc.Model = SplitModelProviderAndID(mc.Model, defaultProvider)
	} else {
		mc.Provider = NormalizeProvider(mc.Provider)
		if mc.Provider == "elevenlabs" {
			if _, strippedModel, found := strings.Cut(mc.Model, "/"); found {
				strippedModel = strings.TrimSpace(strippedModel)
				if strippedModel != "" {
					mc.Model = strippedModel
				}
			}
		}
	}
	if mc.Provider == "antigravity" && mc.AuthMethod == "" {
		mc.AuthMethod = "oauth"
	}
}
