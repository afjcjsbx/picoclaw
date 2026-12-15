//go:build !no_mcp

package mcp

import (
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func cloneServerStatus(status ServerStatus) ServerStatus {
	status.Tools = append([]*sdkmcp.Tool(nil), status.Tools...)
	status.Config.Args = append([]string(nil), status.Config.Args...)
	status.Config.Env = cloneStringMap(status.Config.Env)
	status.Config.Headers = cloneStringMap(status.Config.Headers)
	return status
}

func (m *Manager) setServerStatus(
	name string,
	cfg config.MCPServerConfig,
	state ConnectionState,
	err error,
	tools []*sdkmcp.Tool,
) {
	if m == nil {
		return
	}
	status := ServerStatus{
		Name:   name,
		Config: cfg,
		State:  state,
		Tools:  append([]*sdkmcp.Tool(nil), tools...),
	}
	if err != nil {
		status.Error = err.Error()
	}
	m.mu.Lock()
	m.statuses[name] = status
	m.mu.Unlock()
}

func (m *Manager) setServerStatusLocked(
	name string,
	cfg config.MCPServerConfig,
	state ConnectionState,
	err error,
	tools []*sdkmcp.Tool,
) {
	status := ServerStatus{
		Name:   name,
		Config: cfg,
		State:  state,
		Tools:  append([]*sdkmcp.Tool(nil), tools...),
	}
	if err != nil {
		status.Error = err.Error()
	}
	m.statuses[name] = status
}

// GetServerStatuses returns a defensive copy of all known configured server states.
func (m *Manager) GetServerStatuses() map[string]ServerStatus {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make(map[string]ServerStatus, len(m.statuses))
	for name, status := range m.statuses {
		result[name] = cloneServerStatus(status)
	}
	return result
}

func initialServerState(globalEnabled bool, cfg config.MCPServerConfig) ConnectionState {
	if !globalEnabled || !cfg.Enabled {
		return ConnectionDisabled
	}
	return ConnectionDisconnected
}
