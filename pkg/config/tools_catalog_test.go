package config

import "testing"

func TestToolCatalogUniqueNames(t *testing.T) {
	seen := make(map[string]struct{}, len(toolCatalog))
	for _, spec := range toolCatalog {
		if spec.Name == "" {
			t.Fatal("tool catalog contains an empty name")
		}
		if _, ok := seen[spec.Name]; ok {
			t.Fatalf("duplicate tool catalog entry %q", spec.Name)
		}
		seen[spec.Name] = struct{}{}
		if spec.Description == "" || spec.Category == "" {
			t.Fatalf("tool %q is missing description or category", spec.Name)
		}
	}
}

func TestToolCatalogToggleRoundTrip(t *testing.T) {
	for _, spec := range toolCatalog {
		if spec.ReadOnly {
			continue
		}
		t.Run(spec.Name, func(t *testing.T) {
			cfg := DefaultConfig()
			for _, enabled := range []bool{false, true} {
				if err := cfg.SetToolEnabled(spec.Name, enabled); err != nil {
					t.Fatalf("SetToolEnabled(%q, %v) = %v", spec.Name, enabled, err)
				}
				if got := toolSpecEnabled(cfg, spec); got != enabled {
					t.Fatalf("tool %q enabled = %v, want %v", spec.Name, got, enabled)
				}
			}
		})
	}
}

func toolSpecEnabled(cfg *Config, spec ToolSpec) bool {
	switch {
	case spec.Name == "memory":
		return cfg.Agents.Defaults.Memory.Enabled
	case spec.Discovery:
		return cfg.Tools.MCP.Discovery.Enabled
	default:
		return cfg.Tools.IsToolEnabled(spec.Key())
	}
}

func TestSetToolEnabledDependencies(t *testing.T) {
	tests := []struct {
		name   string
		enable string
		check  func(*Config) bool
	}{
		{name: "find_skills", enable: "find_skills", check: func(c *Config) bool { return c.Tools.Skills.Enabled }},
		{name: "install_skill", enable: "install_skill", check: func(c *Config) bool { return c.Tools.Skills.Enabled }},
		{name: "spawn", enable: "spawn", check: func(c *Config) bool { return c.Tools.Subagent.Enabled }},
		{
			name:   "spawn_status",
			enable: "spawn_status",
			check: func(c *Config) bool {
				return c.Tools.Spawn.Enabled && c.Tools.Subagent.Enabled
			},
		},
		{
			name:   "tool_search",
			enable: "tool_search",
			check: func(c *Config) bool {
				return c.Tools.MCP.Enabled && c.Tools.MCP.Discovery.Enabled
			},
		},
		{
			name:   "subagent",
			enable: "subagent",
			check: func(c *Config) bool {
				return c.Tools.Spawn.Enabled
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Tools.Spawn.Enabled = false
			cfg.Tools.SpawnStatus.Enabled = false
			if err := cfg.SetToolEnabled(tt.enable, true); err != nil {
				t.Fatal(err)
			}
			if !tt.check(cfg) {
				t.Fatalf("enabling %q did not enable its dependency", tt.enable)
			}
		})
	}
}

func TestSetToolEnabledRejectsUnknownAndReadOnly(t *testing.T) {
	cfg := DefaultConfig()
	if err := cfg.SetToolEnabled("not_a_tool", true); err == nil {
		t.Fatal("expected unknown tool to be rejected")
	}
	for _, name := range []string{"delegate", "tool_describe", "tool_call"} {
		if err := cfg.SetToolEnabled(name, true); err == nil {
			t.Fatalf("expected read-only tool %q to be rejected", name)
		}
	}
}

func TestDiscoveryBridgeToolsResolveToDiscoverySwitch(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Tools.MCP.Discovery.Enabled = false
	for _, name := range []string{"tool_search", "tool_describe", "tool_call", mcpDiscoveryConfigKey} {
		if cfg.Tools.IsToolEnabled(name) {
			t.Fatalf("IsToolEnabled(%q) = true, want false", name)
		}
	}

	cfg.Tools.MCP.Discovery.Enabled = true
	for _, name := range []string{"tool_search", "tool_describe", "tool_call", mcpDiscoveryConfigKey} {
		if !cfg.Tools.IsToolEnabled(name) {
			t.Fatalf("IsToolEnabled(%q) = false, want true", name)
		}
	}
}

func TestToolSpecKeyDefaultsToName(t *testing.T) {
	if got := (ToolSpec{Name: "read_file"}).Key(); got != "read_file" {
		t.Fatalf("Key() = %q, want read_file", got)
	}
	if got := (ToolSpec{Name: "web_search", ConfigKey: "web"}).Key(); got != "web" {
		t.Fatalf("Key() = %q, want web", got)
	}
}

func TestWebFetchRequiresWebMasterSwitch(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Tools.Web.Enabled = false
	cfg.Tools.WebFetch.Enabled = true

	if cfg.Tools.IsToolEnabled("web_fetch") {
		t.Fatal("web_fetch must be disabled when tools.web.enabled is false")
	}
	if cfg.Tools.IsToolEnabled("web_search") {
		t.Fatal("web_search must be disabled when tools.web.enabled is false")
	}

	if err := cfg.SetToolEnabled("web_fetch", true); err != nil {
		t.Fatal(err)
	}
	if !cfg.Tools.Web.Enabled || !cfg.Tools.IsToolEnabled("web_fetch") {
		t.Fatal("enabling web_fetch must re-enable the web master switch")
	}

	cfg = DefaultConfig()
	if err := cfg.SetToolEnabled("web_fetch", false); err != nil {
		t.Fatal(err)
	}
	if cfg.Tools.IsToolEnabled("web_fetch") {
		t.Fatal("web_fetch must be disabled by tools.web_fetch.enabled=false")
	}
	if !cfg.Tools.IsToolEnabled("web_search") {
		t.Fatal("disabling web_fetch must not disable web_search")
	}
}
