package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestEphemeralSessionsDoNotPersistToDisk(t *testing.T) {
	workspace := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = workspace
	cfg.Agents.Defaults.MaxToolIterations = 4
	cfg.Agents.Defaults.ContextManager = "seahorse"
	cfg.EphemeralSessions = true

	al := NewAgentLoop(cfg, bus.NewMessageBus(), &mockProvider{})
	defer al.Close()

	if _, ok := al.registry.GetDefaultAgent().Sessions.(*ephemeralSessionStore); !ok {
		t.Fatalf("session store = %T, want *ephemeralSessionStore", al.registry.GetDefaultAgent().Sessions)
	}
	if _, ok := al.contextManager.(*legacyContextManager); !ok {
		t.Fatalf("context manager = %T, want legacy manager for ephemeral sessions", al.contextManager)
	}

	if _, err := al.ProcessDirect(context.Background(), "hello", "cli:default"); err != nil {
		t.Fatalf("ProcessDirect() error = %v", err)
	}

	sessionsDir := filepath.Join(workspace, "sessions")
	if _, err := os.Stat(sessionsDir); !os.IsNotExist(err) {
		t.Fatalf("expected no sessions directory, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "sessions", "seahorse.db")); !os.IsNotExist(err) {
		t.Fatalf("expected no seahorse database, stat err = %v", err)
	}
}
