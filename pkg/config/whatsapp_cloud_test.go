package config

import (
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
