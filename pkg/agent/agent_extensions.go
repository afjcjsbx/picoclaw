//go:build !no_mcp

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	integrationtools "github.com/afjcjsbx/picoclaw/pkg/tools/integration"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

const (
	searchExtensionsToolName = "search_available_extensions"
	manageExtensionsToolName = "manage_extensions"
)

func (al *AgentLoop) registerExtensionManagerTools(cfg *config.Config, agent *AgentInstance, agentID string) {
	if al == nil || agent == nil || !hasAgentSwitchableMCPServers(cfg, agent) {
		return
	}
	agent.Tools.Register(&searchAvailableExtensionsTool{loop: al, agentID: agentID})
	agent.Tools.Register(&manageExtensionsTool{loop: al, agentID: agentID})
}

func hasAgentSwitchableMCPServers(cfg *config.Config, agent *AgentInstance) bool {
	if cfg == nil || !cfg.Tools.IsToolEnabled("mcp") || !cfg.Tools.MCP.Enabled {
		return false
	}
	for name, server := range cfg.Tools.MCP.Servers {
		if server.AgentSwitchable && agent.AllowsMCPServer(name) {
			return true
		}
	}
	return false
}

type searchAvailableExtensionsTool struct {
	loop    *AgentLoop
	agentID string
}

func (t *searchAvailableExtensionsTool) Name() string   { return searchExtensionsToolName }
func (t *searchAvailableExtensionsTool) RootOnly() bool { return true }

func (t *searchAvailableExtensionsTool) Description() string {
	return "List MCP servers the operator marked agent_switchable (with runtime state). Use manage_extensions to enable or disable one. Not available to subagents."
}

func (t *searchAvailableExtensionsTool) Parameters() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "Optional case-insensitive substring filter on the server name.",
			},
		},
	}
}

type extensionEntry struct {
	Name      string `json:"name"`
	Enabled   bool   `json:"enabled"`
	State     string `json:"state"`
	ToolCount int    `json:"tool_count"`
}

func (t *searchAvailableExtensionsTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	if toolshared.ToolIsSubTurn(ctx) {
		return toolshared.ErrorResult("extension management is unavailable in subagent turns")
	}
	if t.loop == nil {
		return toolshared.ErrorResult("extension manager is unavailable")
	}
	if err := rejectExtensionArgs(args, "query"); err != nil {
		return err
	}
	query, _ := args["query"].(string)
	query = strings.ToLower(strings.TrimSpace(query))

	agentID := strings.TrimSpace(toolshared.ToolAgentID(ctx))
	if agentID == "" {
		agentID = t.agentID
	}
	agent, ok := t.loop.GetRegistry().GetAgent(agentID)
	if !ok || agent == nil {
		return toolshared.ErrorResult(fmt.Sprintf("agent %q is unavailable", agentID))
	}
	cfg := t.loop.GetConfig()
	if cfg == nil || !cfg.Tools.IsToolEnabled("mcp") || !cfg.Tools.MCP.Enabled {
		return toolshared.ErrorResult("MCP integration is disabled")
	}

	statuses := t.loop.MCPServerStatuses()
	names := make([]string, 0, len(statuses))
	for name, status := range statuses {
		if !status.Config.AgentSwitchable || !agent.AllowsMCPServer(name) {
			continue
		}
		if query != "" && !strings.Contains(strings.ToLower(name), query) {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	entries := make([]extensionEntry, 0, len(names))
	for _, name := range names {
		status := statuses[name]
		entries = append(entries, extensionEntry{
			Name:      name,
			Enabled:   status.Config.Enabled,
			State:     string(status.State),
			ToolCount: len(status.Tools),
		})
	}
	payload := struct {
		Servers []extensionEntry `json:"servers"`
		Count   int              `json:"count"`
	}{Servers: entries, Count: len(entries)}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return toolshared.ErrorResult("extension list is not JSON-compatible")
	}
	return toolshared.NewToolResult(string(encoded))
}

type manageExtensionsTool struct {
	loop    *AgentLoop
	agentID string
}

func (t *manageExtensionsTool) Name() string   { return manageExtensionsToolName }
func (t *manageExtensionsTool) RootOnly() bool { return true }

func (t *manageExtensionsTool) Description() string {
	return "Enable or disable an MCP server explicitly marked agent_switchable in config. Changes apply only to this process and never rewrite config.json. Disabled by default for unmarked servers and unavailable to subagents."
}

func (t *manageExtensionsTool) Parameters() map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"enable", "disable"},
				"description": "Enable connects the server and registers its tools; disable stops it and removes its tools.",
			},
			"name": map[string]any{
				"type":        "string",
				"description": "Configured MCP server name (must have agent_switchable: true).",
			},
		},
		"required": []string{"action", "name"},
	}
}

func (t *manageExtensionsTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	if toolshared.ToolIsSubTurn(ctx) {
		return toolshared.ErrorResult("extension management is unavailable in subagent turns")
	}
	if t.loop == nil {
		return toolshared.ErrorResult("extension manager is unavailable")
	}
	if err := rejectExtensionArgs(args, "action", "name"); err != nil {
		return err
	}
	action, _ := args["action"].(string)
	action = strings.ToLower(strings.TrimSpace(action))
	if action != "enable" && action != "disable" {
		return toolshared.ErrorResult("action must be enable or disable")
	}
	name, _ := args["name"].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		return toolshared.ErrorResult("name is required")
	}

	cfg := t.loop.GetConfig()
	if cfg == nil || !cfg.Tools.IsToolEnabled("mcp") || !cfg.Tools.MCP.Enabled {
		return toolshared.ErrorResult("MCP integration is disabled")
	}
	serverCfg, ok := cfg.Tools.MCP.Servers[name]
	if !ok {
		return toolshared.ErrorResult(fmt.Sprintf("MCP server %q is not configured", name))
	}
	if !serverCfg.AgentSwitchable {
		return toolshared.ErrorResult(fmt.Sprintf("MCP server %q is not marked agent_switchable", name))
	}

	agentID := strings.TrimSpace(toolshared.ToolAgentID(ctx))
	if agentID == "" {
		agentID = t.agentID
	}
	agent, ok := t.loop.GetRegistry().GetAgent(agentID)
	if !ok || agent == nil {
		return toolshared.ErrorResult(fmt.Sprintf("agent %q is unavailable", agentID))
	}
	if !agent.AllowsMCPServer(name) {
		return toolshared.ErrorResult(fmt.Sprintf("MCP server %q is not available to this agent", name))
	}

	if err := t.loop.ensureMCPInitialized(ctx); err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("MCP initialization failed: %v", err))
	}
	manager := t.loop.mcp.getManager()
	if manager == nil {
		return toolshared.ErrorResult("MCP runtime is not initialized")
	}

	switch action {
	case "enable":
		tools, err := manager.EnableServer(ctx, name)
		if err != nil {
			return toolshared.ErrorResult(fmt.Sprintf("enable MCP server %q: %v", name, err))
		}
		if conn, ok := manager.GetServer(name); ok && conn != nil {
			t.loop.registerMCPToolsForServer(manager, name, conn)
		}
		return extensionActionResult(name, action, true, len(tools))
	case "disable":
		tools, err := manager.DisableServer(name)
		if err != nil {
			return toolshared.ErrorResult(fmt.Sprintf("disable MCP server %q: %v", name, err))
		}
		t.loop.removeMCPServerTools(name, tools)
		return extensionActionResult(name, action, false, 0)
	default:
		return toolshared.ErrorResult("action must be enable or disable")
	}
}

func (al *AgentLoop) removeMCPServerTools(serverName string, tools []*sdkmcp.Tool) {
	if al == nil {
		return
	}
	registry := al.GetRegistry()
	if registry == nil {
		return
	}
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		if tool != nil {
			names = append(names, integrationtools.MCPToolName(serverName, tool.Name))
		}
	}
	for _, id := range registry.ListAgentIDs() {
		agent, ok := registry.GetAgent(id)
		if !ok || agent == nil {
			continue
		}
		if agent.Tools != nil {
			for _, toolName := range names {
				agent.Tools.Unregister(toolName)
			}
		}
		if agent.ContextBuilder != nil {
			agent.ContextBuilder.UnregisterPromptContributor("mcp:" + serverName)
		}
		al.syncMCPResourceToolsForAgent(id, agent, al.mcp.getManager())
	}
}

func extensionActionResult(name, action string, enabled bool, toolCount int) *toolshared.ToolResult {
	payload := struct {
		Server    string `json:"server"`
		Action    string `json:"action"`
		Enabled   bool   `json:"enabled"`
		ToolCount int    `json:"tool_count,omitempty"`
	}{Server: name, Action: action, Enabled: enabled, ToolCount: toolCount}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return toolshared.ErrorResult("extension result is not JSON-compatible")
	}
	return toolshared.NewToolResult(string(encoded))
}

func rejectExtensionArgs(args map[string]any, allowed ...string) *toolshared.ToolResult {
	for name := range args {
		found := false
		for _, candidate := range allowed {
			if name == candidate {
				found = true
				break
			}
		}
		if !found {
			return toolshared.ErrorResult("unknown argument: " + name)
		}
	}
	return nil
}
