//go:build no_mcp

package agent

import (
	"context"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/commands"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/mcp"
)

// This build excludes MCP support (no_mcp tag). The declarations below keep the
// agent's initialization and reload paths unchanged while no MCP server is ever
// started and no MCP tool is ever registered.

type mcpRuntime struct {
	manager *mcpManager // always nil
}

// mcpManager stands in for *mcp.Manager in the reload path.
type mcpManager struct{}

// mcpConn stands in for *mcp.ServerConnection.
type mcpConn struct{ Tools []*mcp.Tool }

func (*mcpManager) Close() error                           { return nil }
func (*mcpManager) CloseWithContext(context.Context) error { return nil }
func (*mcpManager) GetServers() map[string]*mcpConn        { return nil }
func (*mcpManager) GetServer(string) (*mcpConn, bool)      { return nil, false }

func (*mcpRuntime) getManager() *mcpManager      { return nil }
func (*mcpRuntime) reset() *mcpManager           { return nil }
func (*mcpRuntime) takeManager() *mcpManager     { return nil }
func (*mcpRuntime) matchesSignature(string) bool { return false }

// ensureMCPInitialized only warns, once, that configured MCP servers and
// plugins are ignored.
func (al *AgentLoop) ensureMCPInitialized(context.Context) error {
	al.warnNoMCPSupportIgnored()
	return nil
}

func (al *AgentLoop) warnMCPInitFailure(error) {}

func (al *AgentLoop) mcpInitializationConfig() (config.MCPConfig, string, bool) {
	return config.MCPConfig{}, "", false
}

func mcpConnectionSignature(*config.Config, config.MCPConfig, string) string { return "" }

func (al *AgentLoop) registerMCPTools(*mcpManager, config.MCPConfig) error { return nil }

// ReconnectMCPServer reports that MCP support is not part of this build.
func (al *AgentLoop) ReconnectMCPServer(context.Context, string) error { return mcp.ErrUnsupported }

// MCPServerStatuses returns no statuses: there is no MCP runtime.
func (al *AgentLoop) MCPServerStatuses() map[string]mcp.ServerStatus { return nil }

func agentHasDiscoverableMCPServers(*config.Config, map[string]struct{}) bool { return false }

// expandMCPPromptCommand is a no-op without MCP support.
func (al *AgentLoop) expandMCPPromptCommand(
	context.Context,
	bus.InboundMessage,
	*AgentInstance,
	*processOptions,
) (bool, string) {
	return false, ""
}

// listMCPPromptsForAgent returns no prompts without MCP support.
func (al *AgentLoop) listMCPPromptsForAgent(
	context.Context,
	*AgentInstance,
	string,
) ([]commands.MCPServerPrompts, error) {
	return nil, nil
}
