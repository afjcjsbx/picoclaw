package voicerealtime

import (
	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func init() {
	channels.RegisterSafeFactoryFull(
		config.ChannelVoiceRealtime,
		func(cfg *config.Config, bc *config.Channel, settings *config.VoiceRealtimeSettings, b *bus.MessageBus) (*Channel, error) {
			return New(cfg, bc, settings, b)
		},
	)
}
