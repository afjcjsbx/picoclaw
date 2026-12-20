package gateway

import (
	"context"
	"fmt"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/fork"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

// applyForkChildConfig adapts the shared PicoClaw config for a forked child:
// the models, tools, agents, workspace and security stay identical, while the
// listener ports, A2A channel and background services are isolated so several
// children can run beside the parent.
func applyForkChildConfig(cfg *config.Config, child *fork.ChildOptions) error {
	if cfg == nil {
		return fmt.Errorf("fork child: nil config")
	}
	if child == nil {
		return fmt.Errorf("fork child: nil options")
	}

	// Preserve the parent's A2A tuning (limits, streaming, ...) when present,
	// but always use the child's own loopback listener and bearer token.
	settings := config.A2ASettings{}
	if bc := cfg.Channels.Get(config.ChannelA2A); bc != nil {
		if decoded, err := bc.GetDecoded(); err == nil {
			if existing, ok := decoded.(*config.A2ASettings); ok && existing != nil {
				settings = *existing
			}
		}
	}
	settings.Host = "127.0.0.1"
	settings.Port = child.A2APort
	settings.URL = ""
	settings.Name = child.Name
	settings.Description = child.Description
	settings.Tokens = config.SimpleSecureStrings(child.Token)

	bc := &config.Channel{Enabled: true, Type: config.ChannelA2A}
	if err := bc.Decode(&settings); err != nil {
		return fmt.Errorf("fork child: decode A2A settings: %w", err)
	}
	bc.SetName(config.ChannelA2A)
	cfg.Channels = config.ChannelsConfig{config.ChannelA2A: bc}

	cfg.Gateway.Host = "127.0.0.1"
	cfg.Gateway.Port = child.GatewayPort
	cfg.Gateway.HotReload = false

	// Children share the parent's workspace, so workspace-scoped background
	// services must stay with the parent to avoid duplicate execution.
	cfg.Heartbeat.Enabled = false
	cfg.Devices.Enabled = false
	return nil
}

// watchParentProcess cancels the child's run context when the parent process
// disappears, so forked gateways do not linger after their owner exits.
func watchParentProcess(ctx context.Context, parentPID int, onGone func()) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !fork.ProcessAlive(parentPID) {
				logger.WarnCF("fork", "Parent process exited; shutting down forked child", map[string]any{
					"parent_pid": parentPID,
				})
				onGone()
				return
			}
		}
	}
}
