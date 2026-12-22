package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSanitizedSnapshotNilConfig(t *testing.T) {
	var cfg *Config
	snapshot := cfg.SanitizedSnapshot()
	if len(snapshot) != 0 {
		t.Fatalf("SanitizedSnapshot() = %v, want empty map", snapshot)
	}
}

func TestSanitizedSnapshotRedactsSecrets(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Agents.Defaults.ModelName = "test-model"
	cfg.ModelList = SecureModelList{
		{
			ModelName: "test-model",
			Provider:  "openai",
			Model:     "openai/gpt-4o-mini",
			APIKeys:   SimpleSecureStrings("sk-super-secret"),
		},
	}
	cfg.Voice.ElevenLabsAPIKey = "voice-secret"
	cfg.Tools.MCP.Servers = map[string]MCPServerConfig{
		"search": {
			Enabled: true,
			Command: "npx",
			Env: map[string]string{
				"GITHUB_TOKEN": "ghp-secret",
				"MODE":         "fast",
			},
			Headers: map[string]string{
				"Authorization": "Bearer header-secret",
				"X-Trace":       "visible",
			},
		},
		"database": {
			Enabled: true,
			Type:    "http",
			URL:     "postgresql://user:db-password@localhost/db",
		},
	}
	cfg.Tools.Exec.EnvSet = map[string]string{
		"AWS_SECRET_ACCESS_KEY": "exec-secret",
		"PATH":                  "/usr/bin",
	}
	cfg.Plugins.Entries = map[string]PluginEntryConfig{
		"demo": {
			Enabled: true,
			Config: map[string]string{
				"endpoint": "https://example.test/hook?token=plugin-secret",
				"mode":     "fast",
				"api_key":  "plugin-key",
			},
		},
	}

	snapshot := cfg.SanitizedSnapshot()
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("Marshal(snapshot) error: %v", err)
	}
	text := string(encoded)

	for _, secret := range []string{
		"sk-super-secret",
		"voice-secret",
		"ghp-secret",
		"header-secret",
		"exec-secret",
		"plugin-secret",
		"plugin-key",
		"db-password",
	} {
		if strings.Contains(text, secret) {
			t.Fatalf("snapshot leaked %q: %s", secret, text)
		}
	}

	for _, expected := range []string{
		`"model_name":"test-model"`,
		`"model":"openai/gpt-4o-mini"`,
		`"GITHUB_TOKEN":"[REDACTED]"`,
		`"MODE":"[REDACTED]"`,
		`"X-Trace":"[REDACTED]"`,
		`"mode":"fast"`,
		`"self":{"enabled":false,"write":false}`,
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("snapshot missing %q: %s", expected, text)
		}
	}

	if strings.Contains(text, `"api_keys"`) {
		t.Fatalf("snapshot includes api_keys: %s", text)
	}
}

func TestSanitizedSnapshotPreservesSafeTokenLikeFields(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Agents.Defaults.MaxTokens = 2048
	cfg.Agents.Defaults.ContextWindow = 64000
	cfg.Agents.Defaults.SummarizeTokenPercent = 75
	cfg.ModelList = SecureModelList{
		{
			ModelName:     "safe-model",
			Provider:      "openai",
			Model:         "openai/gpt-4o-mini",
			MaxTokens:     1024,
			AuthMethod:    "token",
			SessionHeader: "x-session-id",
		},
	}

	snapshot := cfg.SanitizedSnapshot()
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("Marshal(snapshot) error: %v", err)
	}
	text := string(encoded)

	for _, expected := range []string{
		`"max_tokens":2048`,
		`"context_window":64000`,
		`"summarize_token_percent":75`,
		`"auth_method":"token"`,
		`"session_header":"x-session-id"`,
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("snapshot missing safe field %q: %s", expected, text)
		}
	}
}

func TestSanitizedSnapshotDoesNotMutateConfig(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Voice.ElevenLabsAPIKey = "keep-me"
	cfg.ModelList = SecureModelList{
		{
			ModelName: "test-model",
			Provider:  "openai",
			Model:     "openai/gpt-4o-mini",
			APIKeys:   SimpleSecureStrings("sk-keep-me"),
		},
	}

	_ = cfg.SanitizedSnapshot()

	if cfg.Voice.ElevenLabsAPIKey != "keep-me" {
		t.Fatalf("Voice.ElevenLabsAPIKey = %q, want unchanged", cfg.Voice.ElevenLabsAPIKey)
	}
	if got := cfg.ModelList[0].APIKey(); got != "sk-keep-me" {
		t.Fatalf("APIKey() = %q, want unchanged", got)
	}
}

func TestSanitizedSnapshotRedactsMessageTargetChatIDs(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Tools.Message.Targets = map[string]MessageTarget{
		"me": {
			Channel: "telegram",
			ChatID:  "-1001234567890/8",
			From:    []string{"pico", "discord:998877"},
		},
	}

	encoded, err := json.Marshal(cfg.SanitizedSnapshot())
	if err != nil {
		t.Fatalf("Marshal(snapshot) error: %v", err)
	}
	text := string(encoded)

	for _, raw := range []string{"-1001234567890", "998877"} {
		if strings.Contains(text, raw) {
			t.Fatalf("snapshot leaked %q: %s", raw, text)
		}
	}
	for _, kept := range []string{`"me":`, `"channel":"telegram"`, `"chat_id":"[REDACTED]"`, `"pico"`, `"discord:[REDACTED]"`} {
		if !strings.Contains(text, kept) {
			t.Fatalf("snapshot missing %q: %s", kept, text)
		}
	}
	if cfg.Tools.Message.Targets["me"].ChatID != "-1001234567890/8" {
		t.Fatal("snapshot mutated the live configuration")
	}
}

func TestSanitizedSnapshotRedactsChannelIdentifiers(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Channels = ChannelsConfig{
		"telegram": {
			Enabled:            true,
			Type:               ChannelTelegram,
			AllowFrom:          FlexibleStringSlice{"123456789", "@alice"},
			ReasoningChannelID: "-1001234567890",
		},
		"open": {
			Enabled:   true,
			Type:      ChannelTelegram,
			AllowFrom: FlexibleStringSlice{"*"},
		},
		"unrestricted": {Enabled: true, Type: ChannelTelegram},
	}

	snapshot := cfg.SanitizedSnapshot()
	encoded, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("Marshal(snapshot) error: %v", err)
	}
	text := string(encoded)

	for _, raw := range []string{"123456789", "alice", "-1001234567890"} {
		if strings.Contains(text, raw) {
			t.Fatalf("snapshot leaked %q: %s", raw, text)
		}
	}

	channels := snapshot["channel_list"].(map[string]any)
	telegram := channels["telegram"].(map[string]any)
	if got := telegram["reasoning_channel_id"]; got != redactedConfigValue {
		t.Fatalf("reasoning_channel_id = %v, want redacted", got)
	}
	if got := telegram["allow_from"].([]any); len(got) != 2 || got[0] != redactedConfigValue ||
		got[1] != redactedConfigValue {
		t.Fatalf("allow_from = %v, want two redacted entries", got)
	}
	if got := channels["open"].(map[string]any)["allow_from"].([]any); len(got) != 1 || got[0] != "*" {
		t.Fatalf("wildcard allow_from = %v, want it kept", got)
	}
	if got := channels["unrestricted"].(map[string]any)["reasoning_channel_id"]; got != "" {
		t.Fatalf("empty reasoning_channel_id = %v, want it kept empty", got)
	}
	if cfg.Channels["telegram"].AllowFrom[0] != "123456789" {
		t.Fatal("snapshot mutated the live configuration")
	}
}
