package config

import (
	"path/filepath"
	"testing"
)

func TestLoadConfigIgnoresLegacyGatewayBindOverrides(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := DefaultConfig()
	cfg.Gateway.Host = "legacy.example"
	cfg.Gateway.Port = 18790
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvGatewayHost, "invalid TCP host!")
	t.Setenv("PICOCLAW_GATEWAY_PORT", "invalid TCP port!")
	loaded, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Gateway.Host != cfg.Gateway.Host || loaded.Gateway.Port != cfg.Gateway.Port {
		t.Fatalf("legacy config did not round-trip: %+v", loaded.Gateway)
	}
}
