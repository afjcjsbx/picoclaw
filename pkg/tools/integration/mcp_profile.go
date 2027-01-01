//go:build !no_mcp

package integrationtools

import toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"

// PortableToolProfile projects a pending MCP tool call into the Agent Plugins
// 1.1.0 mcp tool profile.
func (t *MCPTool) PortableToolProfile(args map[string]any) (toolshared.ToolProfile, bool) {
	if t == nil || t.tool == nil {
		return toolshared.ToolProfile{}, false
	}
	arguments := map[string]any{}
	for key, value := range args {
		arguments[key] = value
	}
	return toolshared.ToolProfile{
		Name: toolshared.ProfileMCP,
		Input: map[string]any{
			"name":      t.tool.Name,
			"arguments": arguments,
		},
	}, true
}

// PortableToolProfileResult projects a completed MCP CallToolResult into the
// portable mcp tool result profile. MCP protocol and transport failures do not
// carry the profile.
func (t *MCPTool) PortableToolProfileResult(
	args map[string]any,
	result *toolshared.ToolResult,
) (toolshared.ToolProfileResult, bool) {
	input, ok := t.PortableToolProfile(args)
	if !ok || result == nil || result.PortableProfile == nil ||
		!result.PortableProfile.MCPResultPresent || result.PortableProfile.MCPCallToolResult == nil {
		return toolshared.ToolProfileResult{}, false
	}
	return toolshared.ToolProfileResult{
		Name:   input.Name,
		Input:  input.Input,
		Result: result.PortableProfile.MCPCallToolResult,
	}, true
}
