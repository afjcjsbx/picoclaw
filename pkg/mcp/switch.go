//go:build !no_mcp

package mcp

import (
	"context"
	"fmt"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

// EnableServer connects a configured server at runtime. The server must be
// explicitly marked AgentSwitchable in config; toggling is in-memory only and
// never rewrites config.json.
func (m *Manager) EnableServer(ctx context.Context, name string) ([]*sdkmcp.Tool, error) {
	if m == nil {
		return nil, fmt.Errorf("%w: %q", ErrServerNotFound, name)
	}
	if m.closed.Load() {
		return nil, fmt.Errorf("mcp manager is closed")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	m.reconnectMu.Lock()
	defer m.reconnectMu.Unlock()

	m.mu.RLock()
	status, ok := m.statuses[name]
	conn := m.servers[name]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrServerNotFound, name)
	}
	if !status.Config.AgentSwitchable {
		return nil, fmt.Errorf("%w: %q", ErrNotSwitchable, name)
	}

	// Already live (or a cached lazy placeholder): keep the existing
	// connection and report its tools so a retried enable is idempotent.
	if status.Config.Enabled && conn != nil &&
		(status.State == ConnectionConnected || status.State == ConnectionIdle || conn.Session != nil) {
		return cloneTools(conn.Tools), nil
	}

	cfg := status.Config
	cfg.Enabled = true

	if m.lazyEnabled(cfg) && m.installFromCache(name, cfg) {
		if current, ok := m.GetServer(name); ok && current != nil {
			return cloneTools(current.Tools), nil
		}
		statuses := m.GetServerStatuses()
		return cloneTools(statuses[name].Tools), nil
	}

	if err := m.ConnectServer(ctx, name, cfg); err != nil {
		// Leave the server disabled so the operator/agent can retry enable.
		m.setServerStatus(name, status.Config, ConnectionDisabled, err, nil)
		return nil, err
	}

	if current, ok := m.GetServer(name); ok && current != nil {
		tools := cloneTools(current.Tools)
		if m.lazyEnabled(cfg) && len(m.loadToolCache(name, cfg)) > 0 {
			m.park(name, current)
		}
		return tools, nil
	}
	return nil, nil
}

// DisableServer stops a runtime-enabled server and marks it disabled. It
// returns the tools that were registered for the server so the caller can
// remove them from agent registries.
func (m *Manager) DisableServer(name string) ([]*sdkmcp.Tool, error) {
	if m == nil {
		return nil, fmt.Errorf("%w: %q", ErrServerNotFound, name)
	}
	if m.closed.Load() {
		return nil, fmt.Errorf("mcp manager is closed")
	}

	m.reconnectMu.Lock()
	defer m.reconnectMu.Unlock()

	m.mu.RLock()
	status, ok := m.statuses[name]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrServerNotFound, name)
	}
	if !status.Config.AgentSwitchable {
		return nil, fmt.Errorf("%w: %q", ErrNotSwitchable, name)
	}

	tools := cloneTools(status.Tools)
	cfg := status.Config
	cfg.Enabled = false

	m.mu.Lock()
	conn := m.servers[name]
	delete(m.servers, name)
	m.setServerStatusLocked(name, cfg, ConnectionDisabled, nil, nil)
	m.mu.Unlock()

	if conn != nil {
		if len(tools) == 0 {
			tools = cloneTools(conn.Tools)
		}
		closeReplacedConnection(conn)
	}
	logger.InfoCF("mcp", "MCP server disabled at runtime", map[string]any{"server": name})
	return tools, nil
}

func cloneTools(tools []*sdkmcp.Tool) []*sdkmcp.Tool {
	if len(tools) == 0 {
		return nil
	}
	return append([]*sdkmcp.Tool(nil), tools...)
}
