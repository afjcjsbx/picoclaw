//go:build no_mcp

package agent

import (
	"context"
	"sync"

	"github.com/sipeed/picoclaw/pkg/commands"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/logger"
)

// Plugins are part of the MCP-backed feature set excluded by the no_mcp tag.
// These declarations keep the agent's startup, reload and shutdown paths
// unchanged while no plugin is ever loaded.

type pluginRuntime struct {
	warnOnce sync.Once
}

// startPlugins only warns, once, that enabled plugins are ignored.
func (al *AgentLoop) startPlugins() {
	al.mu.RLock()
	enabled := al.cfg.Plugins.Enabled
	al.mu.RUnlock()
	if !enabled {
		return
	}
	al.plugins.warnOnce.Do(func() {
		logger.WarnCF("agent", "Plugins are enabled but this build excludes plugin support (no_mcp tag); "+
			"they are ignored", nil)
	})
}

func (al *AgentLoop) waitPlugins(context.Context) {}

func (al *AgentLoop) closePlugins(bool) {}

func (al *AgentLoop) listPluginsFunc(*config.Config) func(context.Context) []commands.PluginInfo {
	return nil
}
