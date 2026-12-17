package pico

import (
	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func init() {
	channels.RegisterSafeFactoryFull(
		config.ChannelPico,
		func(cfg *config.Config, bc *config.Channel, c *config.PicoSettings, b *bus.MessageBus) (*PicoChannel, error) {
			ch, err := NewPicoChannel(bc, c, b)
			if err != nil {
				return nil, err
			}
			ch.workspace = cfg.WorkspacePath()
			return ch, nil
		},
	)
	channels.RegisterSafeFactory(config.ChannelPicoClient, NewPicoClientChannel)
}
