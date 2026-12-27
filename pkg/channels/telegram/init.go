package telegram

import (
	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/commands"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func init() {
	channels.RegisterSafeFactoryFull(
		config.ChannelTelegram,
		func(cfg *config.Config, bc *config.Channel, c *config.TelegramSettings, b *bus.MessageBus) (*TelegramChannel, error) {
			return NewTelegramChannel(bc, c, b, WithCommandDefinitionsProvider(func() []commands.Definition {
				return commands.MergeCustomCommandDefinitions(
					commands.BuiltinDefinitions(),
					commands.LoadCustomCommands(cfg.WorkspacePath()),
				)
			}))
		},
	)
}
