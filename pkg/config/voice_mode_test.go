package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeVoiceMode(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"", "off", true},
		{"off", "off", true},
		{" Off ", "off", true},
		{"on", "on", true},
		{"TTS", "tts", true},
		{"loud", "", false},
	} {
		got, err := NormalizeVoiceMode(tc.in)
		if (err == nil) != tc.ok {
			t.Errorf("NormalizeVoiceMode(%q) error = %v, want ok=%v", tc.in, err, tc.ok)
			continue
		}
		if got != tc.want {
			t.Errorf("NormalizeVoiceMode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestVoiceConfigEffectiveMode(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want string
	}{
		{"", "off"},
		{"on", "on"},
		{"tts", "tts"},
		{"bogus", "off"},
	} {
		if got := (VoiceConfig{Mode: tc.mode}).EffectiveMode(); got != tc.want {
			t.Errorf("EffectiveMode(%q) = %q, want %q", tc.mode, got, tc.want)
		}
	}
}

func TestLoadConfigVoiceMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"version":3,"voice":{"mode":"on"}}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := cfg.Voice.EffectiveMode(); got != "on" {
		t.Fatalf("voice mode = %q, want on", got)
	}

	if err := os.WriteFile(path, []byte(`{"version":3,"voice":{"mode":"loud"}}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "voice.mode") {
		t.Fatalf("LoadConfig invalid mode error = %v, want voice.mode error", err)
	}
}

func TestLoadConfigVoiceModeEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"version":3}`), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv("PICOCLAW_VOICE_MODE", "tts")
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if got := cfg.Voice.EffectiveMode(); got != "tts" {
		t.Fatalf("voice mode = %q, want tts", got)
	}
}
