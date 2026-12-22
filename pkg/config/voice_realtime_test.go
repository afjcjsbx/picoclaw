package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadConfigVoiceRealtimeChannel(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.json")
	configJSON := `{
  "version": 3,
  "channel_list": {
    "voice_realtime": {
      "enabled": true,
      "type": "voice_realtime",
      "settings": {
        "model_name": "openai-realtime",
        "voice": "cedar"
      }
    }
  }
}`
	if err := os.WriteFile(configPath, []byte(configJSON), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	securityYAML := `channel_list:
  voice_realtime:
    settings:
      token: "voice-secret"
`
	if err := os.WriteFile(filepath.Join(dir, SecurityConfigFile), []byte(securityYAML), 0o600); err != nil {
		t.Fatalf("write security config: %v", err)
	}

	cfg, err := LoadConfig(configPath)
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	bc := cfg.Channels.Get(ChannelVoiceRealtime)
	if bc == nil {
		t.Fatal("missing voice_realtime channel")
	}
	decoded, err := bc.GetDecoded()
	if err != nil {
		t.Fatalf("GetDecoded() error = %v", err)
	}
	settings, ok := decoded.(*VoiceRealtimeSettings)
	if !ok {
		t.Fatalf("decoded type = %T, want *VoiceRealtimeSettings", decoded)
	}
	if settings.Token.String() != "voice-secret" {
		t.Fatalf("token = %q, want voice-secret", settings.Token.String())
	}
	if settings.ModelName != "openai-realtime" || settings.Voice != "cedar" {
		t.Fatalf("settings = %+v", settings)
	}
	if !settings.RealtimeToolsEnabled() {
		t.Fatal("RealtimeToolsEnabled() = false, want true by default")
	}
}

func TestDefaultConfigIncludesVoiceRealtimeChannel(t *testing.T) {
	bc := DefaultConfig().Channels[ChannelVoiceRealtime]
	if bc == nil {
		t.Fatal("DefaultConfig() missing voice_realtime channel")
	}
	if bc.Type != ChannelVoiceRealtime {
		t.Fatalf("type = %q, want %q", bc.Type, ChannelVoiceRealtime)
	}
}
