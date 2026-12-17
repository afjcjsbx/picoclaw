//go:build !no_mcp

package mcp

import (
	"context"
	"errors"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestManagerEnableAndDisableSwitchableServer(t *testing.T) {
	original := connectServerFunc
	t.Cleanup(func() { connectServerFunc = original })
	calls := 0
	connectServerFunc = func(_ context.Context, _ string, cfg config.MCPServerConfig) (*ServerConnection, error) {
		calls++
		return &ServerConnection{
			Config: cfg,
			Tools:  []*sdkmcp.Tool{{Name: "echo"}},
		}, nil
	}

	mgr := NewManager()
	defer func() { _ = mgr.Close() }()
	cfg := config.MCPConfig{
		ToolConfig: config.ToolConfig{Enabled: true},
		Servers: map[string]config.MCPServerConfig{
			"switch": {
				Enabled:         false,
				AgentSwitchable: true,
				Command:         "fake",
			},
			"locked": {
				Enabled: false,
				Command: "fake",
			},
		},
	}
	if err := mgr.LoadFromMCPConfig(context.Background(), cfg, t.TempDir()); err != nil {
		t.Fatalf("LoadFromMCPConfig() error = %v", err)
	}
	if calls != 0 {
		t.Fatalf("disabled servers connected %d times, want 0", calls)
	}

	if _, err := mgr.EnableServer(context.Background(), "locked"); !errors.Is(err, ErrNotSwitchable) {
		t.Fatalf("EnableServer(locked) error = %v, want ErrNotSwitchable", err)
	}
	tools, err := mgr.EnableServer(context.Background(), "switch")
	if err != nil {
		t.Fatalf("EnableServer(switch) error = %v", err)
	}
	if calls != 1 || len(tools) != 1 || tools[0].Name != "echo" {
		t.Fatalf("EnableServer = tools %v, calls %d", tools, calls)
	}
	status := mgr.GetServerStatuses()["switch"]
	if !status.Config.Enabled || status.State != ConnectionConnected || len(status.Tools) != 1 {
		t.Fatalf("enabled status = %+v", status)
	}
	// Enabling an already-live server is idempotent and does not dial again.
	if _, enableErr := mgr.EnableServer(context.Background(), "switch"); enableErr != nil || calls != 1 {
		t.Fatalf("second EnableServer error = %v, calls = %d", enableErr, calls)
	}

	removed, err := mgr.DisableServer("switch")
	if err != nil {
		t.Fatalf("DisableServer() error = %v", err)
	}
	if len(removed) != 1 || removed[0].Name != "echo" {
		t.Fatalf("DisableServer() removed = %v", removed)
	}
	status = mgr.GetServerStatuses()["switch"]
	if status.Config.Enabled || status.State != ConnectionDisabled {
		t.Fatalf("disabled status = %+v", status)
	}
	if _, err := mgr.DisableServer("locked"); !errors.Is(err, ErrNotSwitchable) {
		t.Fatalf("DisableServer(locked) error = %v, want ErrNotSwitchable", err)
	}
}
