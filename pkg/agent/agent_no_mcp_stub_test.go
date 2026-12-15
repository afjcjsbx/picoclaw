//go:build no_mcp

package agent

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/commands"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/mcp"
)

func TestNoMCPSupportIgnoredWarning(t *testing.T) {
	mcpConfig := func(enabled bool, serverEnabled bool) config.MCPConfig {
		return config.MCPConfig{
			ToolConfig: config.ToolConfig{Enabled: enabled},
			Servers: map[string]config.MCPServerConfig{
				"demo": {Enabled: serverEnabled},
			},
		}
	}
	tests := []struct {
		name        string
		cfg         *config.Config
		wantOK      bool
		wantContain []string
	}{
		{name: "nil config", cfg: nil},
		{
			name: "nothing enabled",
			cfg:  &config.Config{Tools: config.ToolsConfig{MCP: mcpConfig(false, true)}},
		},
		{
			name: "mcp enabled with server",
			cfg: &config.Config{
				Tools: config.ToolsConfig{MCP: mcpConfig(true, true)},
			},
			wantOK:      true,
			wantContain: []string{"MCP servers", "no_mcp"},
		},
		{
			name: "mcp enabled without enabled server",
			cfg: &config.Config{
				Tools: config.ToolsConfig{MCP: mcpConfig(true, false)},
			},
		},
		{
			name: "plugins enabled",
			cfg: &config.Config{
				Plugins: config.PluginsConfig{Enabled: true},
			},
			wantOK:      true,
			wantContain: []string{"Plugins", "no_mcp"},
		},
		{
			name: "mcp servers and plugins enabled",
			cfg: &config.Config{
				Tools:   config.ToolsConfig{MCP: mcpConfig(true, true)},
				Plugins: config.PluginsConfig{Enabled: true},
			},
			wantOK:      true,
			wantContain: []string{"MCP servers and plugins", "no_mcp"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := noMCPSupportIgnoredWarning(tt.cfg)
			if ok != tt.wantOK {
				t.Fatalf("noMCPSupportIgnoredWarning() ok = %v, want %v (message=%q)", ok, tt.wantOK, got)
			}
			for _, want := range tt.wantContain {
				if !strings.Contains(got, want) {
					t.Fatalf("noMCPSupportIgnoredWarning() = %q, want it to contain %q", got, want)
				}
			}
		})
	}
}

func TestNoMCPSupportIgnoredWarningOnce(t *testing.T) {
	t.Run("consumed when MCP and plugins are configured", func(t *testing.T) {
		al, cfg, _, _, cleanup := newTestAgentLoop(t)
		defer cleanup()
		defer al.Close()

		cfg.Tools.MCP = config.MCPConfig{
			ToolConfig: config.ToolConfig{Enabled: true},
			Servers: map[string]config.MCPServerConfig{
				"demo": {Enabled: true},
			},
		}
		cfg.Plugins.Enabled = true

		// Both startup paths call the shared warning; after either one runs the
		// once is consumed, so the other cannot log a second warning.
		al.startPlugins()
		if err := al.ensureMCPInitialized(t.Context()); err != nil {
			t.Fatalf("ensureMCPInitialized() error = %v", err)
		}
		ran := false
		al.plugins.warnOnce.Do(func() { ran = true })
		if ran {
			t.Fatal("warning once was not consumed when MCP and plugins were enabled")
		}
	})

	t.Run("not consumed when nothing is configured", func(t *testing.T) {
		al, _, _, _, cleanup := newTestAgentLoop(t)
		defer cleanup()
		defer al.Close()

		al.startPlugins()
		if err := al.ensureMCPInitialized(t.Context()); err != nil {
			t.Fatalf("ensureMCPInitialized() error = %v", err)
		}
		ran := false
		al.plugins.warnOnce.Do(func() { ran = true })
		if !ran {
			t.Fatal("warning once was consumed without anything to warn about")
		}
	})
}

func TestNoMCPSupportIgnoredLogsSingleWarning(t *testing.T) {
	var buf bytes.Buffer
	logger.RedirectConsole(&buf)
	defer logger.RedirectConsole(os.Stdout)

	al, cfg, _, _, cleanup := newTestAgentLoop(t)
	defer cleanup()
	defer al.Close()

	cfg.Tools.MCP = config.MCPConfig{
		ToolConfig: config.ToolConfig{Enabled: true},
		Servers: map[string]config.MCPServerConfig{
			"demo": {Enabled: true},
		},
	}
	cfg.Plugins.Enabled = true

	al.startPlugins()
	if err := al.ensureMCPInitialized(context.Background()); err != nil {
		t.Fatalf("ensureMCPInitialized() error = %v", err)
	}
	al.startPlugins()

	if got := strings.Count(buf.String(), "MCP servers and plugins are enabled"); got != 1 {
		t.Fatalf("startup warnings = %d, want 1; output=%q", got, buf.String())
	}
}

func TestNoMCPStubsReportUnavailable(t *testing.T) {
	al, cfg, _, _, cleanup := newTestAgentLoop(t)
	defer cleanup()
	defer al.Close()

	if err := al.ReconnectMCPServer(context.Background(), "demo"); !errors.Is(err, mcp.ErrUnsupported) {
		t.Fatalf("ReconnectMCPServer() error = %v, want ErrUnsupported", err)
	}
	if statuses := al.MCPServerStatuses(); statuses != nil {
		t.Fatalf("MCPServerStatuses() = %#v, want nil", statuses)
	}
	if agentHasDiscoverableMCPServers(cfg, nil) {
		t.Fatal("agentHasDiscoverableMCPServers() = true, want false")
	}
	if fn := al.listPluginsFunc(cfg); fn != nil {
		t.Fatalf("listPluginsFunc() = non-nil in a no_mcp build")
	}

	var reply string
	commands.NewExecutor(
		commands.NewRegistry(commands.BuiltinDefinitions()),
		&commands.Runtime{ListPlugins: al.listPluginsFunc(cfg)},
	).Execute(context.Background(), commands.Request{
		Text: "/list plugins",
		Reply: func(text string) error {
			reply = text
			return nil
		},
	})
	if !strings.Contains(reply, "unavailable") {
		t.Fatalf("/list plugins reply = %q, want unavailable message", reply)
	}
}
