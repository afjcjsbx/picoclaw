package voicerealtime

import (
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestBuildRealtimeURL(t *testing.T) {
	tests := []struct {
		base, model, want string
	}{
		{"https://api.openai.com/v1", "gpt-realtime-2.1", "wss://api.openai.com/v1/realtime?model=gpt-realtime-2.1"},
		{
			"https://openrouter.ai/api/v1",
			"openai/gpt-realtime-2.1",
			"wss://openrouter.ai/api/alpha/realtime?model=openai%2Fgpt-realtime-2.1",
		},
		{"http://127.0.0.1:9000/custom/realtime", "m", "ws://127.0.0.1:9000/custom/realtime?model=m"},
	}
	for _, tc := range tests {
		got, err := buildRealtimeURL(tc.base, tc.model)
		if err != nil || got != tc.want {
			t.Errorf("buildRealtimeURL(%q, %q) = %q, %v; want %q", tc.base, tc.model, got, err, tc.want)
		}
	}
	if _, err := buildRealtimeURL("ftp://example.test/v1", "m"); err == nil {
		t.Error("buildRealtimeURL() accepted unsupported scheme")
	}
}

func TestResolveRealtimeModel(t *testing.T) {
	cfg := &config.Config{ModelList: config.SecureModelList{
		{ModelName: "chat", Model: "openai/gpt-5", APIKeys: config.SimpleSecureStrings("chat-key")},
		{
			ModelName: "voice",
			Model:     "openrouter/openai/gpt-realtime-2.1",
			APIKeys:   config.SimpleSecureStrings("voice-key"),
		},
	}}
	model, err := resolveRealtimeModel(cfg, &config.VoiceRealtimeSettings{})
	if err != nil {
		t.Fatalf("resolveRealtimeModel() error = %v", err)
	}
	if model.ModelID != "openai/gpt-realtime-2.1" ||
		model.URL != "wss://openrouter.ai/api/alpha/realtime?model=openai%2Fgpt-realtime-2.1" {
		t.Fatalf("model = %+v", model)
	}
	if model.TranscriptionModel != "" {
		t.Fatalf("TranscriptionModel = %q, want empty for OpenRouter", model.TranscriptionModel)
	}
	if _, err := resolveRealtimeModel(&config.Config{}, &config.VoiceRealtimeSettings{}); err == nil {
		t.Fatal("resolveRealtimeModel() without a model returned nil error")
	}
}

func TestLooksLikeApprovalReply(t *testing.T) {
	for text, want := range map[string]bool{
		"approve": true,
		"DENY":    true,
		"approve 0123456789abcdef0123456789abcdef": true,
		"approve the meeting":                      false,
		"hello":                                    false,
	} {
		if got := looksLikeApprovalReply(text); got != want {
			t.Errorf("looksLikeApprovalReply(%q) = %v, want %v", text, got, want)
		}
	}
}
