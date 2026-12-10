package mcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/sipeed/picoclaw/pkg/logger"
)

var (
	// ErrServerNotFound reports a reconnect request for an unconfigured server.
	ErrServerNotFound = errors.New("mcp server not found")
	// ErrServerDisabled reports a reconnect request for a disabled server or a
	// disabled MCP integration.
	ErrServerDisabled = errors.New("mcp server is disabled")
	// ErrServerConnecting reports a reconnect request while another connection
	// attempt for the same server is still running.
	ErrServerConnecting = errors.New("mcp server is already connecting")
)

// ReconnectServer re-dials one configured server on demand. It works both for
// a live session that was lost and for a server that never connected: in the
// latter case the status snapshot still carries the configuration needed to
// dial it.
//
// The call is serialized with other manual reconnects and reuses the same
// reconnect path as tool-call recovery, so a replacement session is installed
// only after the dial succeeds.
func (m *Manager) ReconnectServer(ctx context.Context, name string) error {
	if m == nil {
		return fmt.Errorf("%w: %q", ErrServerNotFound, name)
	}
	if m.closed.Load() {
		return fmt.Errorf("mcp manager is closed")
	}

	m.reconnectMu.Lock()
	defer m.reconnectMu.Unlock()

	m.mu.RLock()
	status, ok := m.statuses[name]
	conn := m.servers[name]
	if conn != nil {
		// Pinned under the lock park uses, so an idle stop cannot swap conn out
		// before reconnectServer runs and turn this into a silent no-op.
		conn.inflight.Add(1)
	}
	m.mu.RUnlock()
	defer func() {
		if conn != nil {
			conn.release()
		}
	}()
	if m.closed.Load() {
		return fmt.Errorf("mcp manager is closed")
	}
	if !ok {
		return fmt.Errorf("%w: %q", ErrServerNotFound, name)
	}
	if !status.Config.Enabled || status.State == ConnectionDisabled {
		return fmt.Errorf("%w: %q", ErrServerDisabled, name)
	}
	if status.State == ConnectionConnecting {
		return fmt.Errorf("%w: %q", ErrServerConnecting, name)
	}

	logger.InfoCF("mcp", "Manual MCP reconnect requested", map[string]any{"server": name})
	if conn != nil {
		next, err := m.reconnectServer(ctx, name, conn)
		if err != nil {
			return err
		}
		// A lazy server may have been idle-stopped again right after the redial.
		conn.release()
		conn, err = m.ensureStarted(ctx, name, next) // released by the deferred call above
		return err
	}
	return m.ConnectServer(ctx, name, status.Config)
}
