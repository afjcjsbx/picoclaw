package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDeprecatedConfigWarningsSummarizeMessageThreshold(t *testing.T) {
	t.Setenv("PICOCLAW_AGENTS_DEFAULTS_SUMMARIZE_MESSAGE_THRESHOLD", "")

	withField := []byte(`{"version":3,"agents":{"defaults":{"summarize_message_threshold":20}}}`)
	warnings := DeprecatedConfigWarnings(withField)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "summarize_message_threshold is deprecated and ignored") {
		t.Fatalf("warnings = %v, want one deprecation warning", warnings)
	}

	withoutField := []byte(`{"version":3,"agents":{"defaults":{"summarize_token_percent":75}}}`)
	if got := DeprecatedConfigWarnings(withoutField); len(got) != 0 {
		t.Fatalf("warnings without deprecated field = %v, want none", got)
	}

	t.Setenv("PICOCLAW_AGENTS_DEFAULTS_SUMMARIZE_MESSAGE_THRESHOLD", "30")
	if got := DeprecatedConfigWarnings(withoutField); len(got) != 1 {
		t.Fatalf("warnings with env override = %v, want one deprecation warning", got)
	}
}

func TestDeprecatedSummarizeMessageThresholdNotSerializedByDefault(t *testing.T) {
	t.Setenv("PICOCLAW_AGENTS_DEFAULTS_SUMMARIZE_MESSAGE_THRESHOLD", "")

	cfg := DefaultConfig()
	if cfg.Agents.Defaults.SummarizeMessageThreshold != 0 {
		t.Fatalf(
			"default SummarizeMessageThreshold = %d, want 0 (unset)",
			cfg.Agents.Defaults.SummarizeMessageThreshold,
		)
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(encoded), "summarize_message_threshold") {
		t.Fatalf("default config still serializes deprecated field: %s", encoded)
	}
}
