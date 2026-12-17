package mcp

import (
	"errors"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// ConnectionState is the observable lifecycle state of a configured MCP server.
type ConnectionState string

const (
	ConnectionDisabled     ConnectionState = "disabled"
	ConnectionDisconnected ConnectionState = "disconnected"
	ConnectionConnecting   ConnectionState = "connecting"
	ConnectionConnected    ConnectionState = "connected"
	ConnectionIdle         ConnectionState = "idle" // lazy stdio server, process not running
	ConnectionError        ConnectionState = "error"
)

// ServerStatus is a point-in-time runtime snapshot. Config and tool schemas are
// intentionally kept internal to PicoClaw; API layers must convert this value to
// DashboardServer before returning it to a browser.
type ServerStatus struct {
	Name   string
	Config config.MCPServerConfig
	State  ConnectionState
	Error  string
	Tools  []*Tool
}

var (
	// ErrServerNotFound reports a reconnect request for an unconfigured server.
	ErrServerNotFound = errors.New("mcp server not found")
	// ErrServerDisabled reports a reconnect request for a disabled server or a
	// disabled MCP integration.
	ErrServerDisabled = errors.New("mcp server is disabled")
	// ErrServerConnecting reports a reconnect request while another connection
	// attempt for the same server is still running.
	ErrServerConnecting = errors.New("mcp server is already connecting")
	// ErrUnsupported reports an MCP operation in a build made with the no_mcp tag.
	ErrUnsupported = errors.New("MCP support is not included in this build (built with the no_mcp tag)")
	// ErrNotSwitchable reports an agent request to change a server that was
	// not explicitly marked agent_switchable by the operator.
	ErrNotSwitchable = errors.New("mcp server is not agent-switchable")
)

func cloneStringMap(input map[string]string) map[string]string {
	if input == nil {
		return nil
	}
	result := make(map[string]string, len(input))
	for key, value := range input {
		result[key] = value
	}
	return result
}
