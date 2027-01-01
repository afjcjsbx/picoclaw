package providers

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/providers/common"
)

type fakeProvider struct{}

func (fakeProvider) Chat(context.Context, []Message, []ToolDefinition, string, map[string]any) (*LLMResponse, error) {
	return &LLMResponse{}, nil
}
func (fakeProvider) GetDefaultModel() string { return "" }

type fileMediaProvider struct{ fakeProvider }

func (fileMediaProvider) AcceptsFileMedia() bool { return true }

func TestMessagesForProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.png")
	if err := os.WriteFile(path, []byte("png-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	ref := common.NewFileMediaRef("image/png", path)
	msgs := []Message{{Role: "user", Media: []string{ref}}}

	if got := MessagesForProvider(fileMediaProvider{}, msgs); got[0].Media[0] != ref {
		t.Fatal("a provider that streams file media must keep the reference")
	}
	got := MessagesForProvider(fakeProvider{}, msgs)
	if !strings.HasPrefix(got[0].Media[0], "data:image/png;base64,") {
		t.Fatalf("a provider without the capability must get a data URL, got %q", got[0].Media[0])
	}
	if msgs[0].Media[0] != ref {
		t.Fatal("the caller's messages must not be modified")
	}
}

// The capability must survive the wrappers the factory puts around a provider,
// and must be absent where the serializer cannot stream.
func TestFactoryProvidersReportFileMediaCapability(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.ModelConfig
		want bool
	}{
		{"openrouter", config.ModelConfig{Model: "openrouter/google/gemini-2.5-pro"}, true},
		{"openrouter with schema transform", config.ModelConfig{
			Model: "openrouter/google/gemini-2.5-pro", ToolSchemaTransform: "simple",
		}, true},
		{"openai-compatible custom base", config.ModelConfig{
			Model: "openai/some-model", APIBase: "http://localhost:8000/v1",
		}, true},
		{"openai native uses the Responses API", config.ModelConfig{Model: "openai/gpt-4o"}, false},
		{"anthropic via its OpenAI-compatible endpoint", config.ModelConfig{Model: "anthropic/claude-sonnet-4"}, true},
		{"anthropic native messages", config.ModelConfig{
			Model: "anthropic-messages/claude-sonnet-4", APIBase: "https://api.anthropic.com/v1",
		}, false},
		{"gemini native", config.ModelConfig{Model: "gemini/gemini-2.5-pro"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg
			cfg.ModelName = "m"
			cfg.APIKeys = config.SimpleSecureStrings("key")
			provider, _, err := CreateProviderFromConfig(&cfg)
			if err != nil {
				t.Fatal(err)
			}
			capable, ok := provider.(FileMediaCapable)
			if got := ok && capable.AcceptsFileMedia(); got != tc.want {
				t.Fatalf("AcceptsFileMedia = %v (implements=%v), want %v", got, ok, tc.want)
			}
		})
	}
}
