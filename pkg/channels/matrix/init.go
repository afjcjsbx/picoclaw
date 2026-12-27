package matrix

import (
	"path/filepath"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func init() {
	channels.RegisterSafeFactoryFull(
		config.ChannelMatrix,
		func(cfg *config.Config, bc *config.Channel, c *config.MatrixSettings, b *bus.MessageBus) (*MatrixChannel, error) {
			cryptoPath := c.CryptoDatabasePath
			if cryptoPath == "" {
				cryptoPath = filepath.Join(cfg.WorkspacePath(), "matrix")
			}
			return NewMatrixChannel(bc, c, b, cryptoPath)
		},
	)
}
