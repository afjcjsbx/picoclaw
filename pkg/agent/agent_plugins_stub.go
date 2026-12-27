//go:build no_mcp

package agent

import (
	"context"
	"sync"

	"github.com/afjcjsbx/picoclaw/pkg/commands"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// Plugins are part of the MCP-backed feature set excluded by the no_mcp tag.
// These declarations keep the agent's startup, reload and shutdown paths
// unchanged while no plugin is ever loaded.

type pluginRuntime struct {
	warnOnce sync.Once // shared with the MCP startup warning
}

// startPlugins only warns, once, that configured MCP servers and enabled
// plugins are ignored.
func (al *AgentLoop) startPlugins() {
	al.warnNoMCPSupportIgnored()
}

func (al *AgentLoop) waitPlugins(context.Context) {}

func (al *AgentLoop) closePlugins(bool) {}

func (al *AgentLoop) listPluginsFunc(*config.Config) func(context.Context) []commands.PluginInfo {
	return nil
}
