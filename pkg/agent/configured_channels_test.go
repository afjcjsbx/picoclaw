package agent

import (
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestFormatConfiguredChannels(t *testing.T) {
	channels := config.ChannelsConfig{
		"telegram": {
			Enabled:   true,
			Type:      "telegram",
			AllowFrom: config.FlexibleStringSlice{"123456789"},
			OutboundTargets: map[string]string{
				"me":    "123456789",
				"group": "-1001234567890/8",
			},
			Settings: config.RawNode(`{"token":"super-secret-token"}`),
		},
		"disabled": {
			Enabled:   false,
			Type:      "discord",
			AllowFrom: config.FlexibleStringSlice{"999"},
			OutboundTargets: map[string]string{
				"hidden": "raw-hidden-target",
			},
		},
		"custom-key": {
			Enabled: true,
			Type:    "slack",
		},
		"inferred": {
			Enabled: true,
		},
		"multi": {
			Enabled: true,
			Type:    "telegram",
			OutboundTargets: map[string]string{
				"b": "raw-b",
				"a": "raw-a",
			},
		},
	}

	got := formatConfiguredChannels(channels)
	if !strings.HasPrefix(got, "## Configured Channels\n") {
		t.Fatalf("unexpected header:\n%s", got)
	}
	if strings.Contains(got, "disabled") || strings.Contains(got, "discord") {
		t.Fatalf("disabled channel rendered:\n%s", got)
	}
	for _, leaked := range []string{
		"123456789", "-1001234567890", "raw-hidden-target", "raw-a", "raw-b",
		"999", "allow_from", "super-secret-token", "hidden",
	} {
		if strings.Contains(got, leaked) {
			t.Fatalf("configured channels leaked %q:\n%s", leaked, got)
		}
	}

	wantLines := []string{
		"- custom-key (type: slack)",
		"- inferred (type: inferred)",
		"- multi (type: telegram; targets: a, b)",
		"- telegram (type: telegram; targets: group, me)",
	}
	lastIndex := -1
	for _, want := range wantLines {
		idx := strings.Index(got, want)
		if idx == -1 {
			t.Fatalf("missing line %q in:\n%s", want, got)
		}
		if idx <= lastIndex {
			t.Fatalf("line %q is out of order in:\n%s", want, got)
		}
		lastIndex = idx
	}
}

func TestFormatConfiguredChannelsEmptyWhenNoneEnabled(t *testing.T) {
	channels := config.ChannelsConfig{
		"telegram": {Enabled: false, Type: "telegram"},
	}
	if got := formatConfiguredChannels(channels); got != "" {
		t.Fatalf("formatConfiguredChannels() = %q, want empty", got)
	}
	if got := formatConfiguredChannels(nil); got != "" {
		t.Fatalf("formatConfiguredChannels(nil) = %q, want empty", got)
	}
}

func TestBuildDynamicContextIncludesConfiguredChannels(t *testing.T) {
	cb := (&ContextBuilder{}).WithConfiguredChannels(config.ChannelsConfig{
		"telegram": {
			Enabled:   true,
			Type:      "telegram",
			AllowFrom: config.FlexibleStringSlice{"123456789"},
			OutboundTargets: map[string]string{
				"me": "123456789",
			},
		},
	})

	got := cb.buildDynamicContext("pico", "pico:session-1", "pico-user", "", "")
	if !strings.Contains(got, "## Current Session\nChannel: pico\nChat ID: pico:session-1") {
		t.Fatalf("dynamic context missing current session:\n%s", got)
	}
	if !strings.Contains(got, "## Configured Channels\nEnabled outbound channels.") {
		t.Fatalf("dynamic context missing configured channels section:\n%s", got)
	}
	if !strings.Contains(got, "- telegram (type: telegram; targets: me)") {
		t.Fatalf("dynamic context missing telegram alias:\n%s", got)
	}
	if strings.Contains(got, "123456789") || strings.Contains(got, "allow_from") {
		t.Fatalf("dynamic context leaked allow_from or target ID:\n%s", got)
	}
}

func TestNewAgentInstanceExposesConfiguredChannels(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         t.TempDir(),
				ModelName:         "test-model",
				MaxTokens:         1234,
				MaxToolIterations: 5,
			},
		},
	}
	cfg.Channels = config.ChannelsConfig{
		"telegram": {
			Enabled:   true,
			Type:      "telegram",
			AllowFrom: config.FlexibleStringSlice{"123456789"},
			OutboundTargets: map[string]string{
				"me": "123456789",
			},
		},
	}

	instance := NewAgentInstance(nil, &cfg.Agents.Defaults, cfg, &mockProvider{})
	messages := instance.ContextBuilder.BuildMessagesFromPrompt(PromptBuildRequest{
		CurrentMessage: "hello",
		Channel:        "pico",
		ChatID:         "pico:session-1",
	})
	if len(messages) == 0 {
		t.Fatal("BuildMessagesFromPrompt returned no messages")
	}
	system := messages[0].Content
	want := "- telegram (type: telegram; targets: me)"
	if !strings.Contains(system, want) {
		t.Fatalf("system prompt missing configured channel %q:\n%s", want, system)
	}
	if strings.Contains(system, "123456789") || strings.Contains(system, "allow_from") {
		t.Fatalf("system prompt leaked allow_from or target ID:\n%s", system)
	}
}
