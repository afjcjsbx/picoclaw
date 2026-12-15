//go:build !no_mcp

package mcp

import sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

// Supported reports whether MCP support is compiled into this build.
const Supported = true

// Tool is the MCP tool description exchanged with servers.
type Tool = sdkmcp.Tool
