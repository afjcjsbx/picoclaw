package voicerealtime

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

const (
	defaultRealtimeVoice = "marin"
	defaultInstructions  = "You are PicoClaw, a helpful voice assistant. Speak naturally and concisely. " +
		"Use the available tools to inspect files, run commands, search the web, and take actions. " +
		"Never claim an action succeeded unless a tool result confirms it; after a tool result, summarize the outcome briefly."
)

type realtimeModel struct {
	ModelID            string
	URL                string
	Proxy              string
	Headers            http.Header
	Voice              string
	TranscriptionModel string
	Instructions       string
	ToolsEnabled       bool
}

func resolveRealtimeModel(cfg *config.Config, settings *config.VoiceRealtimeSettings) (*realtimeModel, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config is unavailable")
	}
	if settings == nil {
		settings = &config.VoiceRealtimeSettings{}
	}

	mc, err := findRealtimeModelConfig(cfg, settings.ModelName)
	if err != nil {
		return nil, err
	}
	if mc.APIKey() == "" {
		return nil, fmt.Errorf("realtime model %q has no API key", mc.ModelName)
	}

	protocol, modelID := providers.ExtractProtocol(mc)
	if modelID == "" {
		return nil, fmt.Errorf("realtime model %q has an empty model id", mc.ModelName)
	}
	if protocol != "openai" && protocol != "openrouter" {
		return nil, fmt.Errorf(
			"realtime model %q: unsupported provider %q (expected openai or openrouter)",
			mc.ModelName,
			protocol,
		)
	}

	apiBase := providers.ResolveAPIBase(mc)
	wsURL, err := buildRealtimeURL(apiBase, modelID)
	if err != nil {
		return nil, fmt.Errorf("realtime model %q: %w", mc.ModelName, err)
	}

	headers := make(http.Header)
	headers.Set("Authorization", "Bearer "+mc.APIKey())

	voice := strings.TrimSpace(settings.Voice)
	if voice == "" {
		voice = defaultRealtimeVoice
	}
	instructions := strings.TrimSpace(settings.Instructions)
	if instructions == "" {
		instructions = defaultInstructions
	}
	// OpenRouter's realtime alpha rejects input transcription settings on
	// OpenAI realtime models, so only request it from the official endpoint.
	transcription := ""
	if protocol == "openai" && strings.EqualFold(hostOf(apiBase), "api.openai.com") {
		transcription = "gpt-transcribe"
	}

	return &realtimeModel{
		ModelID:            modelID,
		URL:                wsURL,
		Proxy:              strings.TrimSpace(mc.Proxy),
		Headers:            headers,
		Voice:              voice,
		TranscriptionModel: transcription,
		Instructions:       instructions,
		ToolsEnabled:       settings.RealtimeToolsEnabled(),
	}, nil
}

func findRealtimeModelConfig(cfg *config.Config, modelName string) (*config.ModelConfig, error) {
	if modelName = strings.TrimSpace(modelName); modelName != "" {
		mc, err := cfg.GetModelConfig(modelName)
		if err != nil {
			return nil, fmt.Errorf("voice_realtime model_name %q: %w", modelName, err)
		}
		if mc == nil {
			return nil, fmt.Errorf("voice_realtime model_name %q is empty", modelName)
		}
		return mc, nil
	}
	for _, mc := range cfg.ModelList {
		if mc != nil && mc.APIKey() != "" && strings.Contains(strings.ToLower(mc.Model), "realtime") {
			return mc, nil
		}
	}
	return nil, fmt.Errorf("voice_realtime requires a model_list entry with a realtime model (set settings.model_name)")
}

func buildRealtimeURL(apiBase, modelID string) (string, error) {
	apiBase = strings.TrimSpace(apiBase)
	if apiBase == "" {
		apiBase = "https://api.openai.com/v1"
	}
	u, err := url.Parse(apiBase)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("invalid api_base %q", apiBase)
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("invalid api_base %q: unsupported scheme", apiBase)
	}

	path := strings.TrimRight(u.Path, "/")
	if strings.EqualFold(u.Hostname(), "openrouter.ai") {
		if !strings.HasSuffix(path, "/realtime") {
			if path == "" || path == "/api" || path == "/api/v1" || path == "/v1" {
				path = "/api/alpha/realtime"
			} else {
				path += "/realtime"
			}
		}
	} else if !strings.HasSuffix(path, "/realtime") {
		if path == "" || path == "/v1" {
			path = "/v1/realtime"
		} else {
			path += "/realtime"
		}
	}
	u.Path = path
	q := u.Query()
	if q.Get("model") == "" {
		q.Set("model", modelID)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func hostOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return u.Hostname()
}
