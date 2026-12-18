package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMCPCallTimeoutConfig(t *testing.T) {
	defaults := DefaultConfig()
	if got := defaults.Tools.MCP.GetCallTimeout(); got != 120*time.Second {
		t.Fatalf("default MCP call timeout = %v, want 120s", got)
	}
	if got := defaults.Tools.MCP.CallTimeoutSeconds; got != DefaultMCPCallTimeoutSeconds {
		t.Fatalf("default CallTimeoutSeconds = %d, want %d", got, DefaultMCPCallTimeoutSeconds)
	}

	cfg := &MCPConfig{CallTimeoutSeconds: 45}
	if got := cfg.GetCallTimeout(); got != 45*time.Second {
		t.Fatalf("GetCallTimeout() = %v, want 45s", got)
	}
	if got := cfg.EffectiveCallTimeout(MCPServerConfig{}); got != 45*time.Second {
		t.Fatalf("EffectiveCallTimeout(no override) = %v, want 45s", got)
	}
	if got := cfg.EffectiveCallTimeout(MCPServerConfig{CallTimeoutSeconds: 7}); got != 7*time.Second {
		t.Fatalf("EffectiveCallTimeout(override) = %v, want 7s", got)
	}

	zero := &MCPConfig{}
	if got := zero.GetCallTimeoutSeconds(); got != DefaultMCPCallTimeoutSeconds {
		t.Fatalf("zero config GetCallTimeoutSeconds() = %d, want default", got)
	}
	if got := zero.EffectiveCallTimeout(MCPServerConfig{CallTimeoutSeconds: -1}); got != 120*time.Second {
		t.Fatalf("negative override = %v, want global default", got)
	}

	// A huge value must clamp instead of overflowing into a non-positive timeout.
	huge := &MCPConfig{CallTimeoutSeconds: int(^uint(0) >> 1)}
	if got := huge.GetCallTimeout(); got <= 0 {
		t.Fatalf("huge timeout = %v, want a positive clamped duration", got)
	}
}

func TestLoadConfig_MCPCallTimeoutEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"version":3,"tools":{"mcp":{"enabled":true}}}`), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Setenv("PICOCLAW_TOOLS_MCP_CALL_TIMEOUT_SECONDS", "75")

	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := cfg.Tools.MCP.CallTimeoutSeconds; got != 75 {
		t.Fatalf("env call_timeout_seconds = %d, want 75", got)
	}
	if got := cfg.Tools.MCP.GetCallTimeout(); got != 75*time.Second {
		t.Fatalf("env GetCallTimeout() = %v, want 75s", got)
	}
}

func TestLoadConfig_MCPCallTimeout(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{
		"version": 3,
		"tools": {
			"mcp": {
				"enabled": true,
				"call_timeout_seconds": 90,
				"servers": {
					"fast": {"enabled": true, "command": "echo", "call_timeout_seconds": 15},
					"default": {"enabled": true, "command": "echo"}
				}
			}
		}
	}`), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := cfg.Tools.MCP.GetCallTimeout(); got != 90*time.Second {
		t.Fatalf("global call timeout = %v, want 90s", got)
	}
	if got := cfg.Tools.MCP.EffectiveCallTimeout(cfg.Tools.MCP.Servers["fast"]); got != 15*time.Second {
		t.Fatalf("fast server timeout = %v, want 15s", got)
	}
	if got := cfg.Tools.MCP.EffectiveCallTimeout(cfg.Tools.MCP.Servers["default"]); got != 90*time.Second {
		t.Fatalf("default server timeout = %v, want 90s", got)
	}
}
