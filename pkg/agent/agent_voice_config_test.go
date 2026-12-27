package agent

import (
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func newVoiceModeTestLoop(t *testing.T, mode string, withProvider bool) *AgentLoop {
	t.Helper()
	cfg := &config.Config{Agents: config.AgentsConfig{Defaults: config.AgentDefaults{
		Workspace: t.TempDir(), ModelName: "test-model", MaxTokens: 4096, MaxToolIterations: 10,
	}}}
	cfg.Voice.Mode = mode
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "reply"})
	if withProvider {
		al.mu.Lock()
		al.ttsProvider = voiceTestTTSProvider{}
		al.mu.Unlock()
	}
	return al
}

func TestVoiceModeConfigDefault(t *testing.T) {
	for _, tc := range []struct {
		name         string
		mode         string
		withProvider bool
		want         string
	}{
		{name: "unset", want: "off"},
		{name: "off", mode: "off", withProvider: true, want: "off"},
		{name: "on", mode: "on", withProvider: true, want: "on"},
		{name: "tts", mode: "tts", withProvider: true, want: "tts"},
		{name: "on without provider", mode: "on", want: "off"},
		{name: "tts without provider", mode: "tts", want: "off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			al := newVoiceModeTestLoop(t, tc.mode, tc.withProvider)
			if got := al.voiceMode("session"); got != tc.want {
				t.Fatalf("voiceMode() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestVoiceModeSessionOverrideBeatsConfigDefault(t *testing.T) {
	al := newVoiceModeTestLoop(t, "on", true)
	if err := al.setVoiceMode("session", "off"); err != nil {
		t.Fatalf("setVoiceMode: %v", err)
	}
	if got := al.voiceMode("session"); got != "off" {
		t.Fatalf("voiceMode() after override = %q, want off", got)
	}
}
