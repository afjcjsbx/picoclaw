package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultConfig_SMS(t *testing.T) {
	cfg := DefaultConfig()
	bc := cfg.Channels[ChannelSMS]
	require.NotNil(t, bc)
	assert.False(t, bc.Enabled)
	assert.Equal(t, ChannelSMS, bc.Type)

	decoded, err := bc.GetDecoded()
	require.NoError(t, err)
	smsCfg, ok := decoded.(*SMSSettings)
	require.True(t, ok)
	assert.Equal(t, "/webhook/sms", smsCfg.WebhookPath)
	assert.False(t, smsCfg.InsecureNoSignature)
	assert.Contains(t, bc.SecureFieldNames(), "auth_token")
}

func TestConfigExample_SMS(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "config", "config.example.json"))
	require.NoError(t, err)

	var cfg Config
	require.NoError(t, json.Unmarshal(data, &cfg))

	bc := cfg.Channels.Get(ChannelSMS)
	require.NotNil(t, bc)
	assert.False(t, bc.Enabled)
	assert.Equal(t, ChannelSMS, bc.Type)
	decoded, err := bc.GetDecoded()
	require.NoError(t, err)
	smsCfg, ok := decoded.(*SMSSettings)
	require.True(t, ok)
	assert.NotEmpty(t, smsCfg.AccountSID)
	assert.NotEmpty(t, smsCfg.AuthToken.String())
	assert.NotEmpty(t, smsCfg.PhoneNumber)
	assert.NotEmpty(t, smsCfg.WebhookURL)
	assert.Equal(t, "/webhook/sms", smsCfg.WebhookPath)
}

func TestInitChannelList_SMSDecodesSettingsAndEnv(t *testing.T) {
	t.Setenv("PICOCLAW_CHANNELS_SMS_ACCOUNT_SID", "ACenv")
	t.Setenv("PICOCLAW_CHANNELS_SMS_AUTH_TOKEN", "env-token")
	t.Setenv("PICOCLAW_CHANNELS_SMS_PHONE_NUMBER", "+15550001111")
	t.Setenv("PICOCLAW_CHANNELS_SMS_WEBHOOK_URL", "https://example.com/webhook/sms")

	channels := ChannelsConfig{
		"sms": {
			Enabled: true,
			Type:    ChannelSMS,
			Settings: RawNode(`{
				"account_sid": "ACjson",
				"auth_token": "json-token",
				"phone_number": "+15550002222",
				"webhook_url": "https://old.example.com/webhook/sms",
				"webhook_path": "/custom/sms"
			}`),
		},
	}
	require.NoError(t, InitChannelList(channels))

	decoded, err := channels["sms"].GetDecoded()
	require.NoError(t, err)
	smsCfg, ok := decoded.(*SMSSettings)
	require.True(t, ok)
	assert.Equal(t, "ACenv", smsCfg.AccountSID)
	assert.Equal(t, "env-token", smsCfg.AuthToken.String())
	assert.Equal(t, "+15550001111", smsCfg.PhoneNumber)
	assert.Equal(t, "https://example.com/webhook/sms", smsCfg.WebhookURL)
	assert.Equal(t, "/custom/sms", smsCfg.WebhookPath)
}
