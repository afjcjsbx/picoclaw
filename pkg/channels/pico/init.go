package pico

import (
	"path/filepath"
	"strings"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/channels"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/fileutil"
	"github.com/sipeed/picoclaw/pkg/routing"
)

func init() {
	channels.RegisterFactory(
		config.ChannelPico,
		func(channelName, channelType string, cfg *config.Config, b *bus.MessageBus) (channels.Channel, error) {
			bc := cfg.Channels[channelName]
			decoded, err := bc.GetDecoded()
			if err != nil {
				return nil, err
			}
			c, ok := decoded.(*config.PicoSettings)
			if !ok {
				return nil, channels.ErrSendFailed
			}
			ch, err := NewPicoChannel(bc, c, b)
			if err != nil {
				return nil, err
			}
			ch.workspace = cfg.WorkspacePath()
			ch.agentWorkspaces = picoAgentWorkspaces(cfg)
			if channelName != config.ChannelPico {
				ch.SetName(channelName)
			}
			return ch, nil
		},
	)
	channels.RegisterFactory(
		config.ChannelPicoClient,
		func(channelName, channelType string, cfg *config.Config, b *bus.MessageBus) (channels.Channel, error) {
			bc := cfg.Channels[channelName]
			decoded, err := bc.GetDecoded()
			if err != nil {
				return nil, err
			}
			c, ok := decoded.(*config.PicoClientSettings)
			if !ok {
				return nil, channels.ErrSendFailed
			}
			ch, err := NewPicoClientChannel(bc, c, b)
			if err != nil {
				return nil, err
			}
			if channelName != config.ChannelPicoClient {
				ch.SetName(channelName)
			}
			return ch, nil
		},
	)
}

func picoAgentWorkspaces(cfg *config.Config) map[string]string {
	defaultWorkspace := cfg.WorkspacePath()
	workspaces := make(map[string]string)
	if len(cfg.Agents.List) == 0 {
		workspaces[routing.DefaultAgentID] = defaultWorkspace
		return workspaces
	}
	for i := range cfg.Agents.List {
		agentCfg := &cfg.Agents.List[i]
		id := routing.NormalizeAgentID(agentCfg.ID)
		if strings.TrimSpace(agentCfg.Workspace) != "" {
			workspaces[id] = fileutil.ExpandHome(strings.TrimSpace(agentCfg.Workspace))
			continue
		}
		if agentCfg.Default || id == routing.DefaultAgentID {
			workspaces[id] = defaultWorkspace
			continue
		}
		workspaces[id] = filepath.Join(defaultWorkspace, "..", "workspace-"+id)
	}
	return workspaces
}
