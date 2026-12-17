//go:build !no_mcp

package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func newExtensionTestLoop(t *testing.T, servers map[string]config.MCPServerConfig) *AgentLoop {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = t.TempDir()
	cfg.EphemeralSessions = true
	cfg.Tools.MCP = config.MCPConfig{
		ToolConfig: config.ToolConfig{Enabled: true},
		Servers:    servers,
	}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &mockProvider{})
	t.Cleanup(al.Close)
	return al
}

func TestExtensionManagerToolsRegisteredOnlyForSwitchableServers(t *testing.T) {
	al := newExtensionTestLoop(t, map[string]config.MCPServerConfig{
		"switch": {
			Enabled:         false,
			AgentSwitchable: true,
			Command:         "picoclaw-command-that-does-not-exist-for-extension-tests",
		},
	})
	agent := al.registry.GetDefaultAgent()
	if !agent.Tools.HasRegistered(searchExtensionsToolName) || !agent.Tools.HasRegistered(manageExtensionsToolName) {
		t.Fatal("extension manager tools should be registered when an agent_switchable server exists")
	}

	// A non-switchable disabled server must not enable the tools on its own.
	al2 := newExtensionTestLoop(t, map[string]config.MCPServerConfig{
		"locked": {
			Enabled: false,
			Command: "picoclaw-command-that-does-not-exist-for-extension-tests",
		},
	})
	agent2 := al2.registry.GetDefaultAgent()
	if agent2.Tools.HasRegistered(searchExtensionsToolName) || agent2.Tools.HasRegistered(manageExtensionsToolName) {
		t.Fatal("extension manager tools must not be registered without an agent_switchable server")
	}
}

func TestSearchAvailableExtensionsListsSwitchableServers(t *testing.T) {
	al := newExtensionTestLoop(t, map[string]config.MCPServerConfig{
		"switch": {
			Enabled:         false,
			AgentSwitchable: true,
			Command:         "picoclaw-command-that-does-not-exist-for-extension-tests",
		},
		"locked": {Enabled: false, Command: "fake"},
	})
	if err := al.ensureMCPInitialized(context.Background()); err != nil {
		t.Fatalf("ensureMCPInitialized() error = %v", err)
	}
	agent := al.registry.GetDefaultAgent()
	result := agent.Tools.Execute(
		context.Background(),
		searchExtensionsToolName,
		map[string]any{"query": "swi"},
	)
	if result.IsError {
		t.Fatalf("search_available_extensions error: %s", result.ForLLM)
	}
	var payload struct {
		Servers []extensionEntry `json:"servers"`
		Count   int              `json:"count"`
	}
	if err := json.Unmarshal([]byte(result.ForLLM), &payload); err != nil {
		t.Fatalf("search result is not JSON: %v (%s)", err, result.ForLLM)
	}
	if payload.Count != 1 || len(payload.Servers) != 1 || payload.Servers[0].Name != "switch" ||
		payload.Servers[0].Enabled || payload.Servers[0].State != "disabled" {
		t.Fatalf("unexpected search result: %+v", payload)
	}

	// Subagent turns and non-switchable servers are rejected by manage_extensions.
	ctx := toolshared.WithToolSubTurn(context.Background(), true)
	denied := agent.Tools.Execute(ctx, manageExtensionsToolName, map[string]any{
		"action": "enable", "name": "switch",
	})
	if !denied.IsError || !strings.Contains(denied.ForLLM, "unavailable in subagent") {
		t.Fatalf("subagent manage result = %+v, want error", denied)
	}
	if n := agent.Tools.Clone().RemoveRootOnly(); n != 2 {
		t.Fatalf("RemoveRootOnly removed %d tools, want 2", n)
	}
}

func TestManageExtensionsRejectsUnmarkedServer(t *testing.T) {
	al := newExtensionTestLoop(t, map[string]config.MCPServerConfig{
		"switch": {
			Enabled:         false,
			AgentSwitchable: true,
			Command:         "fake",
		},
		"locked": {Enabled: false, Command: "fake"},
	})
	if err := al.ensureMCPInitialized(context.Background()); err != nil {
		t.Fatalf("ensureMCPInitialized() error = %v", err)
	}
	agent := al.registry.GetDefaultAgent()
	result := agent.Tools.Execute(context.Background(), manageExtensionsToolName, map[string]any{
		"action": "enable", "name": "locked",
	})
	if !result.IsError || !strings.Contains(result.ForLLM, "not marked agent_switchable") {
		t.Fatalf("manage locked result = %+v, want not switchable error", result)
	}
	result = agent.Tools.Execute(context.Background(), manageExtensionsToolName, map[string]any{
		"action": "enable", "name": "missing",
	})
	if !result.IsError {
		t.Fatal("manage missing server should fail")
	}
}
