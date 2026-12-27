package teamswebhook

import (
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func init() {
	channels.RegisterSafeFactory(config.ChannelTeamsWebHook, NewTeamsWebhookChannel)
}
