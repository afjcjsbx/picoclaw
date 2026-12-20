package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
)

const (
	envContextManagerSummarizerModel       = "PICOCLAW_AGENTS_DEFAULTS_CONTEXT_MANAGER_CONFIG_SUMMARIZER_MODEL"
	envContextManagerSummarizerMaxTokens   = "PICOCLAW_AGENTS_DEFAULTS_CONTEXT_MANAGER_CONFIG_SUMMARIZER_MAX_TOKENS"
	envContextManagerSummarizerTemperature = "PICOCLAW_AGENTS_DEFAULTS_CONTEXT_MANAGER_CONFIG_SUMMARIZER_TEMPERATURE"
)

// ContextManagerConfigValues is the parsed subset of
// agents.defaults.context_manager_config understood by the built-in context
// managers.
type ContextManagerConfigValues struct {
	SummarizerModel       string   `json:"summarizer_model,omitempty"`
	SummarizerMaxTokens   int      `json:"summarizer_max_tokens,omitempty"`
	SummarizerTemperature *float64 `json:"summarizer_temperature,omitempty"`
}

// ParseContextManagerConfig decodes agents.defaults.context_manager_config.
// Unknown fields are ignored so manager-specific blocks can carry future keys.
func (d *AgentDefaults) ParseContextManagerConfig() (ContextManagerConfigValues, error) {
	var values ContextManagerConfigValues
	raw := bytes.TrimSpace(d.ContextManagerConfig)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return values, nil
	}
	if err := json.Unmarshal(raw, &values); err != nil {
		return ContextManagerConfigValues{}, fmt.Errorf("agents.defaults.context_manager_config: %w", err)
	}
	values.SummarizerModel = strings.TrimSpace(values.SummarizerModel)
	if values.SummarizerMaxTokens < 0 {
		return ContextManagerConfigValues{}, fmt.Errorf(
			"agents.defaults.context_manager_config.summarizer_max_tokens must not be negative",
		)
	}
	if values.SummarizerTemperature != nil && *values.SummarizerTemperature < 0 {
		return ContextManagerConfigValues{}, fmt.Errorf(
			"agents.defaults.context_manager_config.summarizer_temperature must not be negative",
		)
	}
	return values, nil
}

func applyContextManagerConfigEnv(cfg *Config) error {
	if cfg == nil {
		return nil
	}
	defaults := &cfg.Agents.Defaults
	model, modelSet := contextManagerEnvValue(envContextManagerSummarizerModel)
	maxTokens, maxTokensSet := contextManagerEnvValue(envContextManagerSummarizerMaxTokens)
	temperature, temperatureSet := contextManagerEnvValue(envContextManagerSummarizerTemperature)
	if !modelSet && !maxTokensSet && !temperatureSet {
		return nil
	}

	raw := bytes.TrimSpace(defaults.ContextManagerConfig)
	values := map[string]any{}
	if len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		if err := json.Unmarshal(raw, &values); err != nil {
			return fmt.Errorf("agents.defaults.context_manager_config: %w", err)
		}
	}
	if modelSet {
		values["summarizer_model"] = model
	}
	if maxTokensSet {
		parsed, err := strconv.Atoi(maxTokens)
		if err != nil || parsed < 0 {
			return fmt.Errorf("%s must be a non-negative integer", envContextManagerSummarizerMaxTokens)
		}
		values["summarizer_max_tokens"] = parsed
	}
	if temperatureSet {
		parsed, err := strconv.ParseFloat(temperature, 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed < 0 {
			return fmt.Errorf("%s must be a non-negative number", envContextManagerSummarizerTemperature)
		}
		values["summarizer_temperature"] = parsed
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		return err
	}
	defaults.ContextManagerConfig = encoded
	return nil
}

func contextManagerEnvValue(name string) (string, bool) {
	value, ok := os.LookupEnv(name)
	if !ok {
		return "", false
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return "", false
	}
	return value, true
}
