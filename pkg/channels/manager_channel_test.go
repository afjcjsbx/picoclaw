package channels

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// newChannelCfg builds a minimal *config.Channel with the given type and
// JSON settings, with Enabled set to true.
func newChannelCfg(channelType, settingsJSON string) *config.Channel {
	bc := &config.Channel{
		Enabled: true,
		Type:    channelType,
	}
	if settingsJSON != "" {
		bc.Settings = config.RawNode(settingsJSON)
	}
	return bc
}

// TestCompareChannelConfigs_NoChange: identical configs → no restart.
func TestCompareChannelConfigs_NoChange(t *testing.T) {
	settings, _ := json.Marshal(map[string]any{"token": "abc"})
	old := config.ChannelsConfig{
		"telegram": newChannelCfg(config.ChannelTelegram, string(settings)),
	}
	news := config.ChannelsConfig{
		"telegram": newChannelCfg(config.ChannelTelegram, string(settings)),
	}
	added, removed := compareChannelConfigs(old, news)
	assert.Empty(t, added, "no channel should be added when config is unchanged")
	assert.Empty(t, removed, "no channel should be removed when config is unchanged")
}

// TestCompareChannelConfigs_TokenChange: changing only the secret token must
// restart the channel.
func TestCompareChannelConfigs_TokenChange(t *testing.T) {
	oldSettings, _ := json.Marshal(map[string]any{"token": "old-token"})
	newSettings, _ := json.Marshal(map[string]any{"token": "new-token"})
	old := config.ChannelsConfig{
		"telegram": newChannelCfg(config.ChannelTelegram, string(oldSettings)),
	}
	news := config.ChannelsConfig{
		"telegram": newChannelCfg(config.ChannelTelegram, string(newSettings)),
	}
	added, removed := compareChannelConfigs(old, news)
	assert.Contains(t, added, "telegram", "token change must trigger a restart (added)")
	assert.Contains(t, removed, "telegram", "token change must trigger a restart (removed)")
}

// TestCompareChannelConfigs_NonSecretChange: changing a non-secret field must
// also restart the channel.
func TestCompareChannelConfigs_NonSecretChange(t *testing.T) {
	old := config.ChannelsConfig{
		"telegram": newChannelCfg(config.ChannelTelegram, `{"base_url":"https://api.telegram.org"}`),
	}
	news := config.ChannelsConfig{
		"telegram": newChannelCfg(config.ChannelTelegram, `{"base_url":"https://api.example.org"}`),
	}
	added, removed := compareChannelConfigs(old, news)
	assert.Contains(t, added, "telegram")
	assert.Contains(t, removed, "telegram")
}

// TestCompareChannelConfigs_RenamedMailPasswordChange: a mail channel under
// a custom config key must still hash its secret fields for reloads.
func TestCompareChannelConfigs_RenamedMailPasswordChange(t *testing.T) {
	old := config.ChannelsConfig{
		"workmail": newChannelCfg(
			config.ChannelMail,
			`{"imap_host":"imap.example.com","smtp_host":"smtp.example.com","username":"bot@example.com","password":"old-password"}`,
		),
	}
	news := config.ChannelsConfig{
		"workmail": newChannelCfg(
			config.ChannelMail,
			`{"imap_host":"imap.example.com","smtp_host":"smtp.example.com","username":"bot@example.com","password":"new-password"}`,
		),
	}
	added, removed := compareChannelConfigs(old, news)
	assert.Contains(t, added, "workmail", "renamed mail secret change must restart the channel")
	assert.Contains(t, removed, "workmail")
}

// TestCompareChannelConfigs_ChannelAdded: new enabled channel → added only.
func TestCompareChannelConfigs_ChannelAdded(t *testing.T) {
	old := config.ChannelsConfig{}
	news := config.ChannelsConfig{
		"telegram": newChannelCfg(config.ChannelTelegram, `{"token":"tok"}`),
	}
	added, removed := compareChannelConfigs(old, news)
	assert.Contains(t, added, "telegram")
	assert.Empty(t, removed)
}

// TestCompareChannelConfigs_ChannelRemoved: previously enabled channel disabled
// in new config → removed only.
func TestCompareChannelConfigs_ChannelRemoved(t *testing.T) {
	old := config.ChannelsConfig{
		"telegram": newChannelCfg(config.ChannelTelegram, `{"token":"tok"}`),
	}
	disabled := &config.Channel{Enabled: false, Type: config.ChannelTelegram}
	news := config.ChannelsConfig{"telegram": disabled}
	added, removed := compareChannelConfigs(old, news)
	assert.Empty(t, added)
	assert.Contains(t, removed, "telegram")
}

// TestToChannelConfig_EmptyList: toChannelConfig with empty list produces empty config.
func TestToChannelConfig_EmptyList(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Channels["test"] = &config.Channel{Enabled: true, Settings: config.RawNode(`{}`)}

	cc, err := toChannelConfig(cfg, []string{})
	assert.NoError(t, err)
	assert.Equal(t, 0, len(*cc))
}
