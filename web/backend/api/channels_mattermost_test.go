package api

import (
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestChannelCatalogIncludesMattermost(t *testing.T) {
	item, ok := findChannelCatalogItem("mattermost")
	if !ok {
		t.Fatal("channel catalog is missing mattermost")
	}
	if item.ConfigKey != "mattermost" {
		t.Fatalf("mattermost config key = %q, want %q", item.ConfigKey, "mattermost")
	}

	cfg := config.DefaultConfig()
	resp := buildChannelConfigResponse(cfg, item)
	settings, ok := resp.Config.(map[string]any)
	if !ok {
		t.Fatalf("resp.Config type = %T, want map[string]any", resp.Config)
	}
	if got := settings["base_url"]; got != "http://localhost:8065" {
		t.Fatalf("config.base_url = %#v, want %q", got, "http://localhost:8065")
	}
	if got := settings["enabled"]; got != false {
		t.Fatalf("config.enabled = %#v, want false", got)
	}

	bc := cfg.Channels[config.ChannelMattermost]
	bc.SetSecretField("bot_token", *config.NewSecureString("mattermost-secret"))
	resp = buildChannelConfigResponse(cfg, item)
	settings, ok = resp.Config.(map[string]any)
	if !ok {
		t.Fatalf("resp.Config type = %T, want map[string]any", resp.Config)
	}
	if _, exists := settings["bot_token"]; exists {
		t.Fatalf("config must not expose bot_token: %#v", settings["bot_token"])
	}
	if len(resp.ConfiguredSecrets) != 1 || resp.ConfiguredSecrets[0] != "bot_token" {
		t.Fatalf("configured_secrets = %#v, want [bot_token]", resp.ConfiguredSecrets)
	}
}
