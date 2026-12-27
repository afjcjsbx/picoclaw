package providers

import (
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestModelSupportsAudioInput(t *testing.T) {
	cases := []struct {
		name string
		cfg  *config.ModelConfig
		want bool
	}{
		{
			name: "openai audio preview model detected",
			cfg:  &config.ModelConfig{Model: "openai/gpt-4o-audio-preview"},
			want: true,
		},
		{
			name: "gemini native model detected",
			cfg:  &config.ModelConfig{Model: "gemini/gemini-2.5-flash"},
			want: true,
		},
		{
			name: "openrouter gemini model detected",
			cfg:  &config.ModelConfig{Model: "openrouter/google/gemini-2.5-flash"},
			want: true,
		},
		{
			name: "plain text model not audio capable",
			cfg:  &config.ModelConfig{Model: "openai/gpt-5.4"},
			want: false,
		},
		{
			name: "explicit audio modality on custom model",
			cfg: &config.ModelConfig{
				Model:           "openai/custom-model",
				InputModalities: []string{"text", "audio"},
			},
			want: true,
		},
		{
			name: "explicit modalities without audio are authoritative",
			cfg: &config.ModelConfig{
				Model:           "openai/custom-model",
				InputModalities: []string{"text", "image"},
			},
			want: false,
		},
		{
			name: "explicit modalities can opt out of audio detection",
			cfg: &config.ModelConfig{
				Model:           "openai/gpt-4o-audio-preview",
				InputModalities: []string{"text"},
			},
			want: false,
		},
		{
			name: "anthropic protocol does not carry audio",
			cfg: &config.ModelConfig{
				Model:           "anthropic/claude-sonnet-4.6",
				InputModalities: []string{"text", "audio"},
			},
			want: false,
		},
		{
			name: "antigravity gemini does not serialize audio",
			cfg:  &config.ModelConfig{Model: "antigravity/gemini-2.5-flash"},
			want: false,
		},
		{
			name: "opencode-go gemini route supports audio",
			cfg:  &config.ModelConfig{Model: "opencode-go/gemini-2.5-flash"},
			want: true,
		},
		{
			name: "opencode-go anthropic route does not support audio",
			cfg:  &config.ModelConfig{Model: "opencode-go/qwen3-omni"},
			want: false,
		},
		{
			name: "vllm accepts an explicit audio declaration",
			cfg: &config.ModelConfig{
				Model:           "vllm/qwen2-audio",
				InputModalities: []string{"text", "audio"},
			},
			want: true,
		},
		{
			name: "openai-compatible backends that reject audio parts are unsupported",
			cfg: &config.ModelConfig{
				Model:           "deepseek/deepseek-v4-flash",
				InputModalities: []string{"text", "audio"},
			},
			want: false,
		},
		{
			name: "mistral voxtral uses a different input_audio shape",
			cfg:  &config.ModelConfig{Model: "mistral/voxtral-small-latest"},
			want: false,
		},
		{
			name: "openai oauth builds the Codex backend which only speaks Responses",
			cfg: &config.ModelConfig{
				Model:      "openai/gpt-4o-audio-preview",
				AuthMethod: "oauth",
			},
			want: false,
		},
		{
			name: "openai api key audio goes through chat completions",
			cfg: &config.ModelConfig{
				Model:      "openai/gpt-4o-audio-preview",
				AuthMethod: "api_key",
			},
			want: true,
		},
		{
			name: "azure only speaks the Responses API",
			cfg: &config.ModelConfig{
				Model:           "azure/gpt-4o-audio-preview",
				InputModalities: []string{"text", "audio"},
			},
			want: false,
		},
		{
			name: "opencode-go responses route has no audio part",
			cfg: &config.ModelConfig{
				Model:           "opencode-go/gpt-5.4",
				InputModalities: []string{"text", "audio"},
			},
			want: false,
		},
		{
			name: "nil config is unsupported",
			cfg:  nil,
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ModelSupportsAudioInput(tc.cfg); got != tc.want {
				t.Fatalf("ModelSupportsAudioInput() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNormalizeInputModalities(t *testing.T) {
	mc := &config.ModelConfig{
		ModelName:       "voice",
		Model:           "openai/custom-voice",
		InputModalities: []string{" Text ", "AUDIO", "audio", ""},
	}
	NormalizeIncomingModelConfig(mc, "openai")
	got := mc.InputModalities
	want := []string{"text", "audio"}
	if len(got) != len(want) {
		t.Fatalf("InputModalities = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("InputModalities = %v, want %v", got, want)
		}
	}
}

func TestModelAcceptsAudioMIME(t *testing.T) {
	cases := []struct {
		name string
		cfg  *config.ModelConfig
		mime string
		want bool
	}{
		{"openai takes wav", &config.ModelConfig{Model: "openai/gpt-4o-audio-preview"}, "audio/wav", true},
		{"openai takes mp3", &config.ModelConfig{Model: "openai/gpt-4o-audio-preview"}, "audio/mpeg", true},
		{"openai rejects ogg", &config.ModelConfig{Model: "openai/gpt-4o-audio-preview"}, "audio/ogg", false},
		{"openai rejects webm", &config.ModelConfig{Model: "openai/gpt-4o-audio-preview"}, "audio/webm", false},
		{
			"openrouter rejects m4a",
			&config.ModelConfig{Model: "openrouter/google/gemini-2.5-flash"},
			"audio/mp4",
			false,
		},
		{"gemini takes ogg", &config.ModelConfig{Model: "gemini/gemini-2.5-flash"}, "audio/ogg", true},
		{"gemini takes flac", &config.ModelConfig{Model: "gemini/gemini-2.5-flash"}, "AUDIO/FLAC", true},
		{"gemini rejects webm", &config.ModelConfig{Model: "gemini/gemini-2.5-flash"}, "audio/webm", false},
		{
			"opencode-go gemini route takes ogg",
			&config.ModelConfig{Model: "opencode-go/gemini-2.5-flash"},
			"audio/ogg",
			true,
		},
		{"text model takes nothing", &config.ModelConfig{Model: "openai/gpt-5.4"}, "audio/wav", false},
		{"nil config takes nothing", nil, "audio/wav", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ModelAcceptsAudioMIME(tc.cfg, tc.mime); got != tc.want {
				t.Fatalf("ModelAcceptsAudioMIME(%q) = %v, want %v", tc.mime, got, tc.want)
			}
		})
	}
}
