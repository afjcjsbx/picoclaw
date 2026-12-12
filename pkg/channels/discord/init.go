package discord

import (
	"github.com/sipeed/picoclaw/pkg/audio/tts"
	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/channels"
	"github.com/sipeed/picoclaw/pkg/commands"
	"github.com/sipeed/picoclaw/pkg/config"
)

func init() {
	channels.RegisterSafeFactoryFull(
		config.ChannelDiscord,
		func(cfg *config.Config, bc *config.Channel, c *config.DiscordSettings, b *bus.MessageBus) (*DiscordChannel, error) {
			ch, err := NewDiscordChannel(bc, c, b, WithCommandDefinitionsProvider(func() []commands.Definition {
				return commands.MergeCustomCommandDefinitions(
					commands.BuiltinDefinitions(),
					commands.LoadCustomCommands(cfg.WorkspacePath()),
				)
			}))
			if err == nil {
				ch.tts = tts.DetectTTS(cfg)
			}
			return ch, err
		},
	)
}
