package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/memory"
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

func TestEphemeralSessionsSkipDiskRecallTools(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name           string
		ephemeral      bool
		wantRecallTool bool
	}{
		{name: "ephemeral", ephemeral: true, wantRecallTool: false},
		{name: "persistent", ephemeral: false, wantRecallTool: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			workspace := t.TempDir()
			store, err := memory.NewJSONLStore(filepath.Join(workspace, "sessions"))
			if err != nil {
				t.Fatalf("NewJSONLStore() error = %v", err)
			}
			if err := store.AddMessage(ctx, "cli:default", "user", "persisted secret"); err != nil {
				t.Fatalf("AddMessage() error = %v", err)
			}
			if err := store.Close(); err != nil {
				t.Fatalf("Close() error = %v", err)
			}

			cfg := config.DefaultConfig()
			cfg.Agents.Defaults.Workspace = workspace
			cfg.Agents.Defaults.MaxToolIterations = 4
			cfg.EphemeralSessions = tt.ephemeral

			al := NewAgentLoop(cfg, bus.NewMessageBus(), &mockProvider{})
			defer al.Close()

			agent := al.registry.GetDefaultAgent()
			if got := agent.Tools.HasRegistered("session_search"); got != tt.wantRecallTool {
				t.Fatalf("session_search registered = %v, want %v", got, tt.wantRecallTool)
			}
			if got := agent.Tools.HasRegistered("session_history"); got != tt.wantRecallTool {
				t.Fatalf("session_history registered = %v, want %v", got, tt.wantRecallTool)
			}

			history, err := agent.Sessions.GetHistory(ctx, "cli:default")
			if err != nil {
				t.Fatalf("GetHistory() error = %v", err)
			}
			if tt.ephemeral && len(history) != 0 {
				t.Fatalf("ephemeral session loaded %d persisted messages", len(history))
			}
			if !tt.ephemeral && len(history) == 0 {
				t.Fatal("persistent fixture did not load the stored session history")
			}
		})
	}
}
