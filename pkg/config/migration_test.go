// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// V2 → V3 migration tests
// ---------------------------------------------------------------------------

// TestLoadConfig_UnsupportedVersion verifies that unsupported versions (including
// removed V0 and V1 schemas) return an error.
func TestLoadConfig_UnsupportedVersion(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{
			name: "missing version (V0)",
			raw:  `{"gateway": {"host": "127.0.0.1", "port": 18790}}`,
		},
		{
			name: "version 1",
			raw:  `{"version": 1, "gateway": {"host": "127.0.0.1", "port": 18790}}`,
		},
		{
			name: "future version 99",
			raw:  `{"version": 99, "gateway": {"host": "127.0.0.1", "port": 18790}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			configPath := filepath.Join(tmpDir, "config.json")

			if err := os.WriteFile(configPath, []byte(tt.raw), 0o600); err != nil {
				t.Fatalf("WriteFile: %v", err)
			}

			_, err := LoadConfig(configPath)
			if err == nil {
				t.Fatal("LoadConfig should return error for unsupported version")
			}
			require.Contains(t, err.Error(), "unsupported config version")
		})
	}
}

// TestMigrateV2ToV3 verifies V2 → V3 migration.
// V2 uses flat channel format without "settings" wrapper under "channels".
func TestMigrateV2ToV3(t *testing.T) {
	v2Config := `{
		"version": 2,
		"agents": {
			"defaults": {
				"model": "gpt-4"
			}
		},
		"bindings": [
			{"agent_id": "main", "match": {"channel": "telegram"}}
		],
		"model_list": [
			{"model_name": "gpt-4", "model": "openai/gpt-4", "api_keys": ["sk-test"], "enabled": true}
		],
		"channels": {
			"telegram": {
				"token": "bot-token",
				"base_url": "https://custom.api.com",
				"commands_enabled": false
			},
			"discord": {
				"group_trigger": {
					"mention_only": true
				},
				"proxy": "socks5://localhost:1080"
			},
			"onebot": {
				"ws_url": "ws://localhost:3001",
				"group_trigger_prefix": ["/"]
			}
		}
	}`

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.json")
	require.NoError(t, os.WriteFile(configPath, []byte(v2Config), 0o600))
	m, err := loadConfigMap(configPath)
	require.NoError(t, err)

	err = migrateV2ToV3(m)
	require.NoError(t, err)

	// Version should be set to CurrentVersion
	require.Equal(t, CurrentVersion, m["version"])

	// Legacy bindings and agents.defaults.model should be migrated/cleaned up
	require.NotContains(t, m, "bindings")
	agents := m["agents"].(map[string]any)
	defaults := agents["defaults"].(map[string]any)
	require.Equal(t, "gpt-4", defaults["model_name"])
	require.NotContains(t, defaults, "model")

	// Channels should be converted to nested format under channel_list
	channelList, ok := m["channel_list"].(map[string]any)
	require.True(t, ok, "channel_list should exist")
	require.NotContains(t, m, "channels", "old 'channels' key should be removed")

	// telegram: flat fields moved to settings
	telegram := channelList["telegram"].(map[string]any)
	require.Equal(t, "telegram", telegram["type"])
	require.Equal(t, false, telegram["commands_enabled"])
	tgSettings := telegram["settings"].(map[string]any)
	require.NotContains(t, tgSettings, "commands_enabled")
	require.Equal(t, "bot-token", tgSettings["token"])
	require.Equal(t, "https://custom.api.com", tgSettings["base_url"])

	// discord: group_trigger preserved at top level, proxy moved to settings
	discord := channelList["discord"].(map[string]any)
	require.Equal(t, "discord", discord["type"])
	gt := discord["group_trigger"].(map[string]any)
	require.Equal(t, true, gt["mention_only"])
	discordSettings := discord["settings"].(map[string]any)
	require.Equal(t, "socks5://localhost:1080", discordSettings["proxy"])

	// onebot: group_trigger_prefix moved to group_trigger.prefixes
	onebot := channelList["onebot"].(map[string]any)
	require.Equal(t, "onebot", onebot["type"])
	obGroupTrigger := onebot["group_trigger"].(map[string]any)
	require.Equal(
		t,
		[]any{"/"},
		obGroupTrigger["prefixes"],
		"group_trigger_prefix should be moved to group_trigger.prefixes",
	)
	obSettings := onebot["settings"].(map[string]any)
	require.Equal(t, "ws://localhost:3001", obSettings["ws_url"])
}

// TestMigrateV2ToV3_AlreadyNestedFormat leaves already-nested channels unchanged.
func TestMigrateV2ToV3_AlreadyNestedFormat(t *testing.T) {
	v2Config := `{
		"version": 2,
		"model_list": [
			{"model_name": "gpt-4", "model": "openai/gpt-4"}
		],
		"channels": {
			"telegram": {
				"type": "telegram",
				"settings": {
					"token": "bot-token"
				}
			}
		}
	}`

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.json")
	require.NoError(t, os.WriteFile(configPath, []byte(v2Config), 0o600))
	m, err := loadConfigMap(configPath)
	require.NoError(t, err)

	err = migrateV2ToV3(m)
	require.NoError(t, err)

	channelList := m["channel_list"].(map[string]any)
	telegram := channelList["telegram"].(map[string]any)
	// Should not be double-wrapped
	require.Equal(t, "telegram", telegram["type"])
	settings := telegram["settings"].(map[string]any)
	require.Equal(t, "bot-token", settings["token"])
	// Should NOT have nested settings inside settings
	require.NotContains(t, settings, "settings")
}

func TestMigrateV2ToV3_RejectsNonV2Version(t *testing.T) {
	for _, version := range []any{nil, 0, 1, 3} {
		err := migrateV2ToV3(map[string]any{"version": version})
		require.Error(t, err)
		require.Contains(t, err.Error(), "expected version 2")
	}
}
