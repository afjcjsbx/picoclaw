package config

import (
	"os"
	"strings"
)

const deprecatedSummarizeMessageThreshold = "agents.defaults.summarize_message_threshold"

// deprecatedConfigWarnings returns warnings for settings that are still
// accepted for backward compatibility but have no effect. LoadConfig logs
// these warnings.
func deprecatedConfigWarnings(data []byte) []string {
	var warnings []string
	if configObjectHasPath(data, "agents", "defaults", "summarize_message_threshold") ||
		strings.TrimSpace(os.Getenv("PICOCLAW_AGENTS_DEFAULTS_SUMMARIZE_MESSAGE_THRESHOLD")) != "" {
		warnings = append(
			warnings,
			deprecatedSummarizeMessageThreshold+" is deprecated and ignored; use agents.defaults.summarize_token_percent instead",
		)
	}
	return warnings
}
