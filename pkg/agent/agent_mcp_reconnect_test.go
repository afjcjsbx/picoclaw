//go:build !no_mcp

package agent

import (
	"context"
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/mcp"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
)

func TestRegisterMCPToolsForServerRegistersMissingToolsOnce(t *testing.T) {
	al, cfg, _, _, cleanup := newTestAgentLoop(t)
	defer cleanup()
	defer al.Close()

	cfg.Tools.MCP = config.MCPConfig{
		ToolConfig: config.ToolConfig{Enabled: true},
		Discovery:  config.ToolDiscoveryConfig{Enabled: true},
		Servers: map[string]config.MCPServerConfig{
			"github": {
				Enabled: true,
				Type:    "http",
				URL:     "https://example.invalid/mcp",
			},
		},
	}
	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected a default agent")
	}

	manager := mcp.NewManager()
	conn := &mcp.ServerConnection{
		Tools: []*sdkmcp.Tool{
			{
				Name:        "read_issue",
				Description: "Read an issue",
				InputSchema: map[string]any{"type": "object"},
			},
		},
	}

	al.registerMCPToolsForServer(manager, "github", conn)
	if !agent.Tools.HasRegistered("mcp_github_read_issue") {
		t.Fatal("expected mcp_github_read_issue to be registered")
	}
	if _, ok := agent.Tools.Get(tools.ToolSearchName); !ok {
		t.Fatal("expected tool_search to be installed for a late deferred server")
	}
	if _, ok := agent.Tools.Get(tools.ToolDescribeName); !ok {
		t.Fatal("expected tool_describe to be installed for a late deferred server")
	}
	if _, ok := agent.Tools.Get(tools.ToolCallName); !ok {
		t.Fatal("expected tool_call to be installed for a late deferred server")
	}
	if got := countMCPPromptContributors(agent.ContextBuilder, "github"); got != 1 {
		t.Fatalf("prompt contributors = %d, want 1", got)
	}

	al.registerMCPToolsForServer(manager, "github", conn)
	if got := countMCPPromptContributors(agent.ContextBuilder, "github"); got != 1 {
		t.Fatalf("prompt contributors after second registration = %d, want 1", got)
	}
}

func TestReconnectMCPServerRejectsUnavailableRuntime(t *testing.T) {
	al, cfg, _, _, cleanup := newTestAgentLoop(t)
	defer cleanup()
	defer al.Close()

	if err := al.ReconnectMCPServer(context.Background(), "github"); err == nil ||
		!strings.Contains(err.Error(), "MCP integration is disabled") {
		t.Fatalf("ReconnectMCPServer() error = %v, want disabled integration", err)
	}

	cfg.Tools.MCP = config.MCPConfig{
		ToolConfig: config.ToolConfig{Enabled: true},
		Servers: map[string]config.MCPServerConfig{
			"github": {
				Enabled: true,
				Type:    "http",
				URL:     "https://example.invalid/mcp",
			},
		},
	}
	if err := al.ReconnectMCPServer(context.Background(), "github"); err == nil ||
		!strings.Contains(err.Error(), "MCP runtime is not initialized") {
		t.Fatalf("ReconnectMCPServer() error = %v, want uninitialized runtime", err)
	}
}

func countMCPPromptContributors(builder *ContextBuilder, serverName string) int {
	if builder == nil {
		return 0
	}
	registry := builder.promptRegistry
	if registry == nil {
		return 0
	}
	registry.mu.RLock()
	defer registry.mu.RUnlock()

	count := 0
	for _, contributor := range registry.contributors {
		if candidate, ok := contributor.(mcpServerPromptContributor); ok &&
			candidate.serverName == serverName {
			count++
		}
	}
	return count
}
