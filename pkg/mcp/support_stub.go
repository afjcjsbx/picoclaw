//go:build no_mcp

package mcp

// Supported reports whether MCP support is compiled into this build.
const Supported = false

// Tool is the subset of an MCP tool description the dashboard needs. It only
// exists so shared types compile without the MCP SDK.
type Tool struct {
	Name        string
	Description string
	InputSchema any
}
