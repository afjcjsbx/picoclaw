//go:build !no_mcp

package mcp

import (
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/isolation"
)

func TestMCPIsolationImageSelection(t *testing.T) {
	t.Cleanup(func() { isolation.Configure(config.DefaultConfig()) })

	cfg := config.DefaultConfig()
	cfg.Isolation = config.IsolationConfig{
		Enabled: true,
		Backend: config.IsolationBackendDocker,
		Docker: config.DockerIsolationConfig{
			Image:    "base:latest",
			MCPImage: "mcp:latest",
		},
	}
	isolation.Configure(cfg)

	if got := mcpIsolationImage(config.MCPServerConfig{}); got != "mcp:latest" {
		t.Fatalf("mcpIsolationImage(no override) = %q, want mcp:latest", got)
	}
	if got := mcpIsolationImage(config.MCPServerConfig{IsolationImage: " server:1 "}); got != "server:1" {
		t.Fatalf("mcpIsolationImage(server override) = %q, want server:1", got)
	}

	cfg.Isolation.Docker.MCPImage = ""
	isolation.Configure(cfg)
	if got := mcpIsolationImage(config.MCPServerConfig{}); got != "base:latest" {
		t.Fatalf("mcpIsolationImage(base fallback) = %q, want base:latest", got)
	}
}
