package mcp

import (
	"context"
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

// ElicitationField describes one field of an MCP form elicitation request.
type ElicitationField struct {
	Name        string   `json:"name"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Type        string   `json:"type,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Default     any      `json:"default,omitempty"`
}

// ElicitationRequest is a server-initiated request for user input.
type ElicitationRequest struct {
	Server  string             `json:"server"`
	Mode    string             `json:"mode,omitempty"`
	Message string             `json:"message,omitempty"`
	URL     string             `json:"url,omitempty"`
	Fields  []ElicitationField `json:"fields,omitempty"`
}

// ElicitationResult is the user's answer to an ElicitationRequest.
type ElicitationResult struct {
	Action  string         `json:"action"` // "accept", "decline" or "cancel"
	Content map[string]any `json:"content,omitempty"`
}

// ElicitationHandler asks the originating user for input requested by an MCP
// server. It returns a decline result when no interactive user is available.
type ElicitationHandler func(context.Context, ElicitationRequest) (ElicitationResult, error)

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
