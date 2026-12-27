package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultConfig_Mattermost(t *testing.T) {
	cfg := DefaultConfig()
	bc := cfg.Channels[ChannelMattermost]
	require.NotNil(t, bc)
	assert.False(t, bc.Enabled)
	assert.Equal(t, ChannelMattermost, bc.Type)
	assert.True(t, bc.GroupTrigger.MentionOnly)
	assert.Contains(t, bc.SecureFieldNames(), "bot_token")

	decoded, err := bc.GetDecoded()
	require.NoError(t, err)
	settings, ok := decoded.(*MattermostSettings)
	require.True(t, ok)
	assert.Equal(t, "http://localhost:8065", settings.BaseURL)
	assert.Empty(t, settings.BotToken.String())
}

func TestConfigExample_Mattermost(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "config", "config.example.json"))
	require.NoError(t, err)

	var cfg Config
	require.NoError(t, json.Unmarshal(data, &cfg))

	bc := cfg.Channels.Get(ChannelMattermost)
	require.NotNil(t, bc)
	assert.False(t, bc.Enabled)
	assert.Equal(t, ChannelMattermost, bc.Type)
	assert.True(t, bc.GroupTrigger.MentionOnly)

	decoded, err := bc.GetDecoded()
	require.NoError(t, err)
	settings, ok := decoded.(*MattermostSettings)
	require.True(t, ok)
	assert.Equal(t, "http://localhost:8065", settings.BaseURL)
	assert.NotEmpty(t, settings.BotToken.String())
}

func TestInitChannelList_MattermostDecodesSettingsAndEnv(t *testing.T) {
	t.Setenv("PICOCLAW_CHANNELS_MATTERMOST_BASE_URL", "https://chat.example.com")
	t.Setenv("PICOCLAW_CHANNELS_MATTERMOST_BOT_TOKEN", "env-token")

	channels := ChannelsConfig{
		"mattermost": {
			Enabled: true,
			Type:    ChannelMattermost,
			Settings: RawNode(`{
				"base_url": "https://old.example.com",
				"bot_token": "json-token"
			}`),
		},
	}
	require.NoError(t, InitChannelList(channels))

	decoded, err := channels["mattermost"].GetDecoded()
	require.NoError(t, err)
	settings, ok := decoded.(*MattermostSettings)
	require.True(t, ok)
	assert.Equal(t, "https://chat.example.com", settings.BaseURL)
	assert.Equal(t, "env-token", settings.BotToken.String())
}
