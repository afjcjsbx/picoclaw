//go:build no_mcp

package agent

import (
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

// warnNoMCPSupportIgnored logs a single warning when the configuration enables
// MCP servers or plugins that this build excludes. Both startup paths call it,
// and the shared once keeps a configuration enabling both to one warning.
func (al *AgentLoop) warnNoMCPSupportIgnored() {
	al.mu.RLock()
	cfg := al.cfg
	al.mu.RUnlock()
	message, ok := noMCPSupportIgnoredWarning(cfg)
	if !ok {
		return
	}
	al.plugins.warnOnce.Do(func() {
		logger.WarnCF("agent", message, nil)
	})
}

// noMCPSupportIgnoredWarning describes the configured MCP servers and plugins
// a no_mcp build ignores. It reports false when neither is enabled.
func noMCPSupportIgnoredWarning(cfg *config.Config) (string, bool) {
	if cfg == nil {
		return "", false
	}
	mcpConfigured := false
	if cfg.Tools.IsToolEnabled("mcp") {
		for _, server := range cfg.Tools.MCP.Servers {
			if server.Enabled {
				mcpConfigured = true
				break
			}
		}
	}
	pluginsEnabled := cfg.Plugins.Enabled
	switch {
	case mcpConfigured && pluginsEnabled:
		return "MCP servers and plugins are enabled but this build excludes MCP and plugin support " +
			"(no_mcp tag); they are ignored", true
	case mcpConfigured:
		return "MCP servers are configured but this build excludes MCP support " +
			"(no_mcp tag); they are ignored", true
	case pluginsEnabled:
		return "Plugins are enabled but this build excludes plugin support " +
			"(no_mcp tag); they are ignored", true
	default:
		return "", false
	}
}
