//go:build !no_mcp

package agent

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/commands"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/mcp"
	"github.com/afjcjsbx/picoclaw/pkg/textutil"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

const maxMCPPromptCommandArguments = 32

// expandMCPPromptCommand resolves /mcp-prompt <server> <prompt> key=value...
// into the prompt text and stores it as the turn's user message. The MCP
// server is contacted only at invocation time; listing uses cached metadata.
func (al *AgentLoop) expandMCPPromptCommand(
	ctx context.Context,
	msg bus.InboundMessage,
	agent *AgentInstance,
	opts *processOptions,
) (matched bool, reply string) {
	if opts == nil {
		return false, ""
	}
	cmdName, ok := commands.CommandName(msg.Content)
	if !ok || cmdName != "mcp-prompt" {
		return false, ""
	}
	const usage = "Usage: /mcp-prompt <server> <prompt> [key=value ...]"
	rawArgs := commands.SplitCommandArguments(commands.CommandArguments(msg.Content))
	if len(rawArgs) < 2 {
		return true, usage
	}
	serverArg := strings.TrimSpace(rawArgs[0])
	promptName := strings.TrimSpace(rawArgs[1])
	if serverArg == "" || promptName == "" {
		return true, usage
	}
	if len(rawArgs)-2 > maxMCPPromptCommandArguments {
		return true, fmt.Sprintf("Too many prompt arguments (max %d).", maxMCPPromptCommandArguments)
	}
	params := make(map[string]string, len(rawArgs)-2)
	for _, pair := range rawArgs[2:] {
		key, value, found := strings.Cut(pair, "=")
		key = strings.TrimSpace(key)
		if !found || key == "" {
			return true, fmt.Sprintf("Invalid prompt argument %q: expected key=value.", pair)
		}
		if _, duplicate := params[key]; duplicate {
			return true, fmt.Sprintf("Duplicate prompt argument %q.", key)
		}
		params[key] = value
	}

	cfg := al.GetConfig()
	if cfg == nil || !cfg.Tools.IsToolEnabled("mcp") || !cfg.Tools.MCP.Enabled {
		return true, "MCP integration is disabled."
	}
	if err := al.ensureMCPInitialized(ctx); err != nil {
		return true, fmt.Sprintf("MCP initialization failed: %v", err)
	}
	manager := al.mcp.getManager()
	if manager == nil {
		return true, "MCP runtime is not initialized."
	}
	serverName, found := resolveMCPServerName(manager, serverArg)
	if !found {
		return true, fmt.Sprintf("MCP server '%s' is not configured or not connected.", serverArg)
	}
	if agent != nil && !agent.AllowsMCPServer(serverName) {
		return true, fmt.Sprintf("MCP server '%s' is not available to this agent.", serverName)
	}

	result, err := manager.GetPrompt(ctx, serverName, promptName, params)
	if err != nil {
		return true, fmt.Sprintf("Failed to load MCP prompt %s/%s: %v", serverName, promptName, err)
	}
	text := strings.TrimSpace(toolshared.SanitizeToolLLMContent(mcp.FormatPromptResult(result)))
	if text == "" {
		return true, fmt.Sprintf("MCP prompt %s/%s returned no content.", serverName, promptName)
	}
	limit := cfg.Tools.MCP.GetMaxInlineTextChars()
	if limit <= 0 {
		limit = 16 * 1024
	}
	truncated := false
	if utf8.RuneCountInString(text) > limit {
		text = textutil.TruncateRunes(text, limit)
		truncated = true
	}
	expanded := fmt.Sprintf("[MCP prompt from server %q: %s]\n%s", serverName, promptName, text)
	if truncated {
		expanded += "\n[Prompt truncated to fit the configured MCP inline limit.]"
	}
	opts.Dispatch.UserMessage = expanded
	logger.InfoCF("agent", "Expanded MCP prompt command", map[string]any{
		"server": serverName,
		"prompt": promptName,
	})
	return true, ""
}

func resolveMCPServerName(manager *mcp.Manager, name string) (string, bool) {
	if manager == nil {
		return "", false
	}
	for serverName := range manager.GetServers() {
		if strings.EqualFold(serverName, name) {
			return serverName, true
		}
	}
	return "", false
}

// listMCPPromptsForAgent returns cached prompt metadata visible to one agent.
func (al *AgentLoop) listMCPPromptsForAgent(
	ctx context.Context,
	agent *AgentInstance,
	serverName string,
) ([]commands.MCPServerPrompts, error) {
	cfg := al.GetConfig()
	if cfg == nil {
		return nil, fmt.Errorf("command unavailable: config not loaded")
	}
	if !cfg.Tools.IsToolEnabled("mcp") || !cfg.Tools.MCP.Enabled {
		return nil, fmt.Errorf("MCP integration is disabled")
	}
	if err := al.ensureMCPInitialized(ctx); err != nil {
		logger.WarnCF("agent", "Failed to initialize MCP runtime for prompts command",
			map[string]any{"error": err.Error()})
	}
	manager := al.mcp.getManager()
	if manager == nil {
		return nil, nil
	}
	requested := strings.TrimSpace(serverName)
	servers := manager.GetServers()
	names := make([]string, 0, len(servers))
	if requested != "" {
		resolved, found := resolveMCPServerName(manager, requested)
		if !found {
			return nil, fmt.Errorf("MCP server '%s' is not configured or not connected", requested)
		}
		names = append(names, resolved)
	} else {
		for name := range servers {
			names = append(names, name)
		}
		sort.Strings(names)
	}
	out := make([]commands.MCPServerPrompts, 0, len(names))
	for _, name := range names {
		if agent != nil && !agent.AllowsMCPServer(name) {
			continue
		}
		conn := servers[name]
		if conn == nil {
			continue
		}
		prompts := make([]commands.MCPPromptInfo, 0, len(conn.Prompts))
		for _, prompt := range conn.Prompts {
			if prompt == nil || strings.TrimSpace(prompt.Name) == "" {
				continue
			}
			args := make([]commands.MCPPromptArgumentInfo, 0, len(prompt.Arguments))
			for _, arg := range prompt.Arguments {
				if arg == nil || strings.TrimSpace(arg.Name) == "" {
					continue
				}
				args = append(args, commands.MCPPromptArgumentInfo{
					Name:        arg.Name,
					Description: arg.Description,
					Required:    arg.Required,
				})
			}
			prompts = append(prompts, commands.MCPPromptInfo{
				Name:        prompt.Name,
				Description: prompt.Description,
				Arguments:   args,
			})
		}
		out = append(out, commands.MCPServerPrompts{Server: name, Prompts: prompts})
	}
	return out, nil
}
