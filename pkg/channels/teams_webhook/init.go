package teamswebhook

import (
	"github.com/sipeed/picoclaw/pkg/channels"
	"github.com/sipeed/picoclaw/pkg/config"
)

func init() {
	channels.RegisterSafeFactory(config.ChannelTeamsWebHook, NewTeamsWebhookChannel)
}
