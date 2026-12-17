package commands

import (
	"context"
	"fmt"
	"strings"
)

func mcpPromptsCommand() Definition {
	return Definition{
		Name:        "mcp-prompts",
		Description: "List prompts exposed by MCP servers",
		Usage:       "/mcp-prompts [server]",
		ReadOnly:    true,
		Handler: func(_ context.Context, req Request, rt *Runtime) error {
			if rt == nil || rt.ListMCPPrompts == nil {
				return req.Reply(unavailableMsg)
			}
			serverName := nthToken(req.Text, 1)
			servers, err := rt.ListMCPPrompts(serverName)
			if err != nil {
				return req.Reply(err.Error())
			}
			if len(servers) == 0 {
				if serverName != "" {
					return req.Reply(fmt.Sprintf("MCP server '%s' has no prompts", serverName))
				}
				return req.Reply("No MCP prompts available")
			}
			var lines []string
			lines = append(lines, "MCP prompts:")
			for _, server := range servers {
				if len(server.Prompts) == 0 {
					lines = append(lines, fmt.Sprintf("- `%s`: no prompts", server.Server))
					continue
				}
				lines = append(lines, fmt.Sprintf("- `%s`:", server.Server))
				for _, prompt := range server.Prompts {
					line := fmt.Sprintf("  - `%s`", prompt.Name)
					if len(prompt.Arguments) > 0 {
						parts := make([]string, 0, len(prompt.Arguments))
						for _, arg := range prompt.Arguments {
							argText := arg.Name
							if arg.Required {
								argText += " (required)"
							}
							if arg.Description != "" {
								argText += ": " + arg.Description
							}
							parts = append(parts, argText)
						}
						line += " (args: " + strings.Join(parts, "; ") + ")"
					}
					if prompt.Description != "" {
						line += " — " + prompt.Description
					}
					lines = append(lines, line)
				}
			}
			lines = append(lines, "", "Invoke one with /mcp-prompt <server> <prompt> [key=value ...]")
			return req.Reply(strings.Join(lines, "\n"))
		},
	}
}

func mcpPromptCommand() Definition {
	return Definition{
		Name:        "mcp-prompt",
		Description: "Run an MCP prompt as the next message",
		Usage:       "/mcp-prompt <server> <prompt> [key=value ...]",
		ReadOnly:    false,
	}
}
