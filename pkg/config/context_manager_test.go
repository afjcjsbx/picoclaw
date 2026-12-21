package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestParseContextManagerConfig(t *testing.T) {
	defaults := AgentDefaults{ContextManagerConfig: json.RawMessage(`{
		"summarizer_model": " cheap ",
		"summarizer_max_tokens": 512,
		"summarizer_temperature": 0.2,
		"future_manager_key": true
	}`)}
	got, err := defaults.ParseContextManagerConfig()
	if err != nil {
		t.Fatalf("ParseContextManagerConfig: %v", err)
	}
	if got.SummarizerModel != "cheap" {
		t.Fatalf("SummarizerModel = %q, want cheap", got.SummarizerModel)
	}
	if got.SummarizerMaxTokens != 512 {
		t.Fatalf("SummarizerMaxTokens = %d, want 512", got.SummarizerMaxTokens)
	}
	if got.SummarizerTemperature == nil || *got.SummarizerTemperature != 0.2 {
		t.Fatalf("SummarizerTemperature = %v, want 0.2", got.SummarizerTemperature)
	}
}

func TestParseContextManagerConfigRejectsNegativeValues(t *testing.T) {
	for name, raw := range map[string]string{
		"max tokens":  `{"summarizer_max_tokens":-1}`,
		"temperature": `{"summarizer_temperature":-0.1}`,
	} {
		t.Run(name, func(t *testing.T) {
			defaults := AgentDefaults{ContextManagerConfig: json.RawMessage(raw)}
			if _, err := defaults.ParseContextManagerConfig(); err == nil {
				t.Fatal("ParseContextManagerConfig accepted a negative value")
			}
		})
	}
}

func TestLoadConfigContextManagerEnvOverrides(t *testing.T) {
	t.Setenv(envContextManagerSummarizerModel, "")
	t.Setenv(envContextManagerSummarizerMaxTokens, "")
	t.Setenv(envContextManagerSummarizerTemperature, "")

	path := filepath.Join(t.TempDir(), "config.json")
	body := `{"version":3,"agents":{"defaults":{"context_manager_config":{"summarizer_model":"file-model","summarizer_max_tokens":111,"summarizer_temperature":0.4}}}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	t.Setenv(envContextManagerSummarizerModel, "env-model")
	t.Setenv(envContextManagerSummarizerMaxTokens, "768")
	t.Setenv(envContextManagerSummarizerTemperature, "0.25")

	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	got, err := cfg.Agents.Defaults.ParseContextManagerConfig()
	if err != nil {
		t.Fatalf("ParseContextManagerConfig: %v", err)
	}
	if got.SummarizerModel != "env-model" || got.SummarizerMaxTokens != 768 ||
		got.SummarizerTemperature == nil || *got.SummarizerTemperature != 0.25 {
		t.Fatalf("env overrides not applied: %+v", got)
	}

	emptyPath := filepath.Join(t.TempDir(), "config.json")
	if writeErr := os.WriteFile(emptyPath, []byte(`{"version":3}`), 0o600); writeErr != nil {
		t.Fatalf("write config: %v", writeErr)
	}
	cfg, err = LoadConfig(emptyPath)
	if err != nil {
		t.Fatalf("LoadConfig without context_manager_config: %v", err)
	}
	got, err = cfg.Agents.Defaults.ParseContextManagerConfig()
	if err != nil {
		t.Fatalf("ParseContextManagerConfig: %v", err)
	}
	if got.SummarizerModel != "env-model" || got.SummarizerMaxTokens != 768 {
		t.Fatalf("env overrides with empty block not applied: %+v", got)
	}

	t.Setenv(envContextManagerSummarizerMaxTokens, "-1")
	if _, err := LoadConfig(path); err == nil {
		t.Fatal("LoadConfig accepted negative summarizer_max_tokens")
	}
}
