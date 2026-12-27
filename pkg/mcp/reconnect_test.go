//go:build !no_mcp

package mcp

import (
	"context"
	"errors"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestReconnectServerConnectsNeverConnectedServer(t *testing.T) {
	originalConnectServerFunc := connectServerFunc
	t.Cleanup(func() {
		connectServerFunc = originalConnectServerFunc
	})

	freshConn, _, err := newScriptedServerConnection("session-1", &sdkmcp.CallToolResult{}, nil)
	if err != nil {
		t.Fatalf("newScriptedServerConnection() error = %v", err)
	}
	connectCalls := 0
	connectServerFunc = func(context.Context, string, config.MCPServerConfig) (*ServerConnection, error) {
		connectCalls++
		return freshConn, nil
	}

	mgr := NewManager()
	mgr.statuses["github"] = ServerStatus{
		Name: "github",
		Config: config.MCPServerConfig{
			Enabled: true,
			Type:    "http",
			URL:     "https://example.invalid/mcp",
		},
		State: ConnectionDisconnected,
	}
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	})

	if err := mgr.ReconnectServer(context.Background(), "github"); err != nil {
		t.Fatalf("ReconnectServer() error = %v", err)
	}
	if connectCalls != 1 {
		t.Fatalf("connectCalls = %d, want 1", connectCalls)
	}
	conn, ok := mgr.GetServer("github")
	if !ok {
		t.Fatal("expected github server to be registered after reconnect")
	}
	if conn.Session.ID() != "session-1" {
		t.Fatalf("Session.ID() = %q, want %q", conn.Session.ID(), "session-1")
	}
	if state := mgr.GetServerStatuses()["github"].State; state != ConnectionConnected {
		t.Fatalf("status = %q, want %q", state, ConnectionConnected)
	}
}

func TestReconnectServerRedialsLiveServer(t *testing.T) {
	originalConnectServerFunc := connectServerFunc
	t.Cleanup(func() {
		connectServerFunc = originalConnectServerFunc
	})

	staleConn, _, err := newScriptedServerConnection("session-1", nil, nil)
	if err != nil {
		t.Fatalf("newScriptedServerConnection(stale) error = %v", err)
	}
	freshConn, _, err := newScriptedServerConnection("session-2", &sdkmcp.CallToolResult{}, nil)
	if err != nil {
		t.Fatalf("newScriptedServerConnection(fresh) error = %v", err)
	}
	connectCalls := 0
	connectServerFunc = func(context.Context, string, config.MCPServerConfig) (*ServerConnection, error) {
		connectCalls++
		return freshConn, nil
	}

	mgr := NewManager()
	mgr.servers["github"] = staleConn
	mgr.statuses["github"] = ServerStatus{
		Name:   "github",
		Config: config.MCPServerConfig{Enabled: true, Type: "http", URL: "https://example.invalid/mcp"},
		State:  ConnectionError,
	}
	t.Cleanup(func() {
		if err := mgr.Close(); err != nil {
			t.Fatalf("Close() error = %v", err)
		}
	})

	if err := mgr.ReconnectServer(context.Background(), "github"); err != nil {
		t.Fatalf("ReconnectServer() error = %v", err)
	}
	if connectCalls != 1 {
		t.Fatalf("connectCalls = %d, want 1", connectCalls)
	}
	conn, ok := mgr.GetServer("github")
	if !ok {
		t.Fatal("expected github server to remain registered after reconnect")
	}
	if conn.Session.ID() != "session-2" {
		t.Fatalf("Session.ID() = %q, want %q", conn.Session.ID(), "session-2")
	}
}

func TestReconnectServerRejectsUnavailableTargets(t *testing.T) {
	originalConnectServerFunc := connectServerFunc
	t.Cleanup(func() {
		connectServerFunc = originalConnectServerFunc
	})
	connectServerFunc = func(context.Context, string, config.MCPServerConfig) (*ServerConnection, error) {
		t.Fatal("connectServer must not run for an unavailable target")
		return nil, nil
	}

	tests := []struct {
		name    string
		server  string
		status  ServerStatus
		closed  bool
		wantErr error
	}{
		{
			name:    "unknown server",
			server:  "missing",
			wantErr: ErrServerNotFound,
		},
		{
			name:   "disabled server",
			server: "disabled",
			status: ServerStatus{
				Name:   "disabled",
				Config: config.MCPServerConfig{Enabled: false},
				State:  ConnectionDisabled,
			},
			wantErr: ErrServerDisabled,
		},
		{
			name:   "integration disabled",
			server: "disabled",
			status: ServerStatus{
				Name:   "disabled",
				Config: config.MCPServerConfig{Enabled: true, Type: "http", URL: "https://example.invalid/mcp"},
				State:  ConnectionDisabled,
			},
			wantErr: ErrServerDisabled,
		},
		{
			name:   "already connecting",
			server: "connecting",
			status: ServerStatus{
				Name:   "connecting",
				Config: config.MCPServerConfig{Enabled: true, Type: "http", URL: "https://example.invalid/mcp"},
				State:  ConnectionConnecting,
			},
			wantErr: ErrServerConnecting,
		},
		{
			name:   "closed manager",
			server: "closed",
			status: ServerStatus{
				Name:   "closed",
				Config: config.MCPServerConfig{Enabled: true, Type: "http", URL: "https://example.invalid/mcp"},
				State:  ConnectionDisconnected,
			},
			closed: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr := NewManager()
			if tt.status.Name != "" {
				mgr.statuses[tt.server] = tt.status
			}
			if tt.closed {
				mgr.closed.Store(true)
			}
			err := mgr.ReconnectServer(context.Background(), tt.server)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("ReconnectServer() error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err == nil {
				t.Fatal("ReconnectServer() error = nil, want a closed-manager error")
			}
		})
	}
}

func TestReconnectServerOnNilManager(t *testing.T) {
	var mgr *Manager
	if err := mgr.ReconnectServer(context.Background(), "github"); !errors.Is(err, ErrServerNotFound) {
		t.Fatalf("ReconnectServer() error = %v, want ErrServerNotFound", err)
	}
}
