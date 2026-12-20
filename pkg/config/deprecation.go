package config

import (
	"encoding/json"
	"os"
	"strings"
)

const deprecatedSummarizeMessageThreshold = "agents.defaults.summarize_message_threshold"

// DeprecatedConfigWarnings returns warnings for settings that are still
// accepted for backward compatibility but have no effect. LoadConfig logs
// these warnings; callers validating a config can surface the same list in
// their validation output.
func DeprecatedConfigWarnings(data []byte) []string {
	var warnings []string
	if jsonObjectHasPath(data, "agents", "defaults", "summarize_message_threshold") ||
		strings.TrimSpace(os.Getenv("PICOCLAW_AGENTS_DEFAULTS_SUMMARIZE_MESSAGE_THRESHOLD")) != "" {
		warnings = append(
			warnings,
			deprecatedSummarizeMessageThreshold+" is deprecated and ignored; use agents.defaults.summarize_token_percent instead",
		)
	}
	return warnings
}

func jsonObjectHasPath(data []byte, path ...string) bool {
	var current any
	if err := json.Unmarshal(data, &current); err != nil {
		return false
	}
	for _, key := range path {
		obj, ok := current.(map[string]any)
		if !ok {
			return false
		}
		current, ok = obj[key]
		if !ok {
			return false
		}
	}
	return true
}
