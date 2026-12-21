//go:build !no_mcp

package mcp

import (
	"encoding/json"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

// TestMCPConfigValidationAcceptsFullServerStruct verifies that a fully
// populated MCPServerConfig round-trips through validateConfigDocument without
// error, and that obviously invalid values are rejected.
func TestMCPConfigValidationAcceptsFullServerStruct(t *testing.T) {
	deferred := true
	cfg := &config.Config{}
	cfg.Tools.MCP.Enabled = true
	cfg.Tools.MCP.MaxInlineTextChars = 4096
	cfg.Tools.MCP.Servers = map[string]config.MCPServerConfig{
		"full": {
			Enabled:    true,
			Deferred:   &deferred,
			Command:    "npx",
			Args:       []string{"-y", "@example/server"},
			Env:        map[string]string{"TOKEN": "value"},
			EnvFile:    "server.env",
			InheritEnv: true,
			Type:       "http",
			URL:        "https://example.org/mcp",
			Headers:    map[string]string{"X-Trace": "1"},

			Lazy:               true,
			IdleTimeoutSeconds: 60,
			OAuth: &config.MCPOAuthConfig{
				ClientID:     "client",
				Issuer:       "https://example.org",
				Scopes:       []string{"read"},
				CallbackPort: 8123,
			},
		},
	}

	data, err := json.Marshal(normalizedConfigForSave(cfg))
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if err := validateConfigDocument(data); err != nil {
		t.Fatalf("fully populated MCPServerConfig must pass validation: %v", err)
	}

	const badType = `{"tools":{"mcp":{"enabled":true,"servers":{"x":{"enabled":true,"command":"npx","type":"websocket"}}}}}`
	if err := validateConfigDocument([]byte(badType)); err == nil {
		t.Fatal("validation must reject invalid type value")
	}
}
