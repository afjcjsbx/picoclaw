package whatsapp

import (
	"path/filepath"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/channels"
	"github.com/sipeed/picoclaw/pkg/config"
)

func init() {
	channels.RegisterSafeFactoryFull(
		config.ChannelWhatsAppNative,
		func(cfg *config.Config, bc *config.Channel, c *config.WhatsAppSettings, b *bus.MessageBus) (channels.Channel, error) {
			storePath := c.SessionStorePath
			if storePath == "" {
				storePath = filepath.Join(cfg.WorkspacePath(), "whatsapp")
			}
			return NewWhatsAppNativeChannel(bc, config.ChannelWhatsAppNative, c, b, storePath)
		},
	)
}
