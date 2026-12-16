//go:build no_mcp

package api

import (
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestPluginSkillStubsReturnNoSkills(t *testing.T) {
	cfg := &config.Config{Plugins: config.PluginsConfig{Enabled: true}}

	if items := pluginSkillItems(cfg); len(items) != 0 {
		t.Fatalf("pluginSkillItems() = %#v, want no items", items)
	}
	item := skillSupportItem{Name: "demo-plugin:greet", PluginID: "demo-plugin"}
	if body, ok := pluginSkillBody(cfg, item); ok || body != "" {
		t.Fatalf("pluginSkillBody() = (%q, %v), want (\"\", false)", body, ok)
	}
}
