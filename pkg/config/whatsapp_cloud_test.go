package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWhatsAppCloudSettingsDecode(t *testing.T) {
	channels := ChannelsConfig{
		"whatsapp_cloud": &Channel{
			Enabled: true,
			Type:    ChannelWhatsAppCloud,
			Settings: RawNode(`{
				"phone_number_id": "123456789012345",
				"access_token": "EAA-token",
				"app_secret": "secret",
				"verify_token": "verify",
				"webhook_path": "/webhook/whatsapp_cloud",
				"api_version": "v20.0"
			}`),
		},
	}

	require.NoError(t, InitChannelList(channels))

	decoded, err := channels["whatsapp_cloud"].GetDecoded()
	require.NoError(t, err)
	settings, ok := decoded.(*WhatsAppCloudSettings)
	require.True(t, ok)

	assert.Equal(t, "123456789012345", settings.PhoneNumberID)
	assert.Equal(t, "EAA-token", settings.AccessToken.String())
	assert.Equal(t, "secret", settings.AppSecret.String())
	assert.Equal(t, "verify", settings.VerifyToken.String())
	assert.Equal(t, "/webhook/whatsapp_cloud", settings.WebhookPath)
	assert.Equal(t, "v20.0", settings.APIVersion)
}

func TestWhatsAppCloudSettingsFromSecurityFile(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfgJSON := fmt.Sprintf(`{
  "version": %d,
  "channel_list": {
    "whatsapp_cloud": {
      "enabled": true,
      "type": "whatsapp_cloud",
      "settings": {
        "phone_number_id": "123456789012345",
        "webhook_path": "/webhook/whatsapp_cloud",
        "api_version": "v20.0"
      }
    }
  }
}`, CurrentVersion)
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgJSON), 0o600))

	sec := `channel_list:
  whatsapp_cloud:
    settings:
      access_token: EAA-secret
      app_secret: app-secret
      verify_token: verify-secret
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, SecurityConfigFile), []byte(sec), 0o600))

	check := func(cfg *Config) {
		t.Helper()
		channel := cfg.Channels["whatsapp_cloud"]
		require.NotNil(t, channel)

		decoded, err := channel.GetDecoded()
		require.NoError(t, err)
		settings, ok := decoded.(*WhatsAppCloudSettings)
		require.True(t, ok, "decoded as %T", decoded)

		assert.Equal(t, "123456789012345", settings.PhoneNumberID)
		assert.Equal(t, "EAA-secret", settings.AccessToken.String())
		assert.Equal(t, "app-secret", settings.AppSecret.String())
		assert.Equal(t, "verify-secret", settings.VerifyToken.String())
	}

	cfg, err := LoadConfig(cfgPath)
	require.NoError(t, err)
	check(cfg)

	require.NoError(t, SaveConfig(cfgPath, cfg))
	rawConfig, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	assert.NotContains(t, string(rawConfig), "EAA-secret")
	assert.NotContains(t, string(rawConfig), "app-secret")
	assert.NotContains(t, string(rawConfig), "verify-secret")

	rawSecurity, err := os.ReadFile(filepath.Join(dir, SecurityConfigFile))
	require.NoError(t, err)
	assert.Contains(t, string(rawSecurity), "EAA-secret")
	assert.Contains(t, string(rawSecurity), "app-secret")
	assert.Contains(t, string(rawSecurity), "verify-secret")

	cfg, err = LoadConfig(cfgPath)
	require.NoError(t, err)
	check(cfg)
}

func TestDefaultChannelsIncludeWhatsAppCloud(t *testing.T) {
	channels := defaultChannels()
	channel, ok := channels["whatsapp_cloud"]
	require.True(t, ok)
	assert.Equal(t, ChannelWhatsAppCloud, channel.Type)

	decoded, err := channel.GetDecoded()
	require.NoError(t, err)
	settings, ok := decoded.(*WhatsAppCloudSettings)
	require.True(t, ok)
	assert.Equal(t, "/webhook/whatsapp_cloud", settings.WebhookPath)
	assert.Equal(t, "v20.0", settings.APIVersion)
}
