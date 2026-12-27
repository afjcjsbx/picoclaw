// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestGetModelConfig_Found(t *testing.T) {
	cfg := &Config{
		Version: CurrentVersion,
		ModelList: []*ModelConfig{
			{ModelName: "test-model", Model: "openai/gpt-4o", APIKeys: SimpleSecureStrings("key1")},
			{ModelName: "other-model", Model: "anthropic/claude", APIKeys: SimpleSecureStrings("key2")},
		},
	}

	result, err := cfg.GetModelConfig("test-model")
	if err != nil {
		t.Fatalf("GetModelConfig() error = %v", err)
	}
	if result.Model != "openai/gpt-4o" {
		t.Errorf("Model = %q, want %q", result.Model, "openai/gpt-4o")
	}
}

func TestGetModelConfig_NotFound(t *testing.T) {
	cfg := &Config{
		ModelList: []*ModelConfig{
			{ModelName: "test-model", Model: "openai/gpt-4o", APIKeys: SimpleSecureStrings("key1")},
		},
	}

	_, err := cfg.GetModelConfig("nonexistent")
	if err == nil {
		t.Fatal("GetModelConfig() expected error for nonexistent model")
	}
}

func TestGetModelConfig_EmptyList(t *testing.T) {
	cfg := &Config{
		ModelList: []*ModelConfig{},
	}

	_, err := cfg.GetModelConfig("any-model")
	if err == nil {
		t.Fatal("GetModelConfig() expected error for empty model list")
	}
}

func TestGetModelConfig_RoundRobin(t *testing.T) {
	cfg := &Config{
		ModelList: []*ModelConfig{
			{ModelName: "lb-model", Model: "openai/gpt-4o-1", APIKeys: SimpleSecureStrings("key1")},
			{ModelName: "lb-model", Model: "openai/gpt-4o-2", APIKeys: SimpleSecureStrings("key2")},
			{ModelName: "lb-model", Model: "openai/gpt-4o-3", APIKeys: SimpleSecureStrings("key3")},
		},
	}

	// Test round-robin distribution
	results := make(map[string]int)
	for range 30 {
		result, err := cfg.GetModelConfig("lb-model")
		if err != nil {
			t.Fatalf("GetModelConfig() error = %v", err)
		}
		results[result.Model]++
	}

	// Each model should appear roughly 10 times (30 calls / 3 models)
	for model, count := range results {
		if count < 5 || count > 15 {
			t.Errorf("Model %s appeared %d times, expected ~10", model, count)
		}
	}
}

func TestGetModelConfig_RoundRobinStartsFromFirstMatch(t *testing.T) {
	rrCounter.Store(0)

	cfg := &Config{
		ModelList: []*ModelConfig{
			{ModelName: "lb-model", Model: "openai/gpt-4o-1", APIKeys: SimpleSecureStrings("key1")},
			{ModelName: "lb-model", Model: "openai/gpt-4o-2", APIKeys: SimpleSecureStrings("key2")},
			{ModelName: "lb-model", Model: "openai/gpt-4o-3", APIKeys: SimpleSecureStrings("key3")},
		},
	}

	wantOrder := []string{
		"openai/gpt-4o-1",
		"openai/gpt-4o-2",
		"openai/gpt-4o-3",
		"openai/gpt-4o-1",
		"openai/gpt-4o-2",
	}

	for i, want := range wantOrder {
		result, err := cfg.GetModelConfig("lb-model")
		if err != nil {
			t.Fatalf("GetModelConfig() call %d error = %v", i, err)
		}
		if result.Model != want {
			t.Fatalf("GetModelConfig() call %d model = %q, want %q", i, result.Model, want)
		}
	}
}

func TestGetModelConfig_Concurrent(t *testing.T) {
	cfg := &Config{
		ModelList: []*ModelConfig{
			{ModelName: "concurrent-model", Model: "openai/gpt-4o-1", APIKeys: SimpleSecureStrings("key1")},
			{ModelName: "concurrent-model", Model: "openai/gpt-4o-2", APIKeys: SimpleSecureStrings("key2")},
		},
	}

	const goroutines = 100
	const iterations = 10

	var wg sync.WaitGroup
	errors := make(chan error, goroutines*iterations)

	for range goroutines {
		wg.Go(func() {
			for range iterations {
				_, err := cfg.GetModelConfig("concurrent-model")
				if err != nil {
					errors <- err
				}
			}
		})
	}

	wg.Wait()
	close(errors)

	for err := range errors {
		t.Errorf("Concurrent GetModelConfig() error: %v", err)
	}
}

func TestModelConfig_StreamingConfig(t *testing.T) {
	t.Run("loads streaming enabled", func(t *testing.T) {
		var cfg ModelConfig
		err := json.Unmarshal([]byte(`{
			"model_name": "stream-model",
			"model": "openai/gpt-5.4",
			"streaming": {"enabled": true}
		}`), &cfg)
		if err != nil {
			t.Fatalf("Unmarshal() error = %v", err)
		}
		if !cfg.Streaming.Enabled {
			t.Fatal("Streaming.Enabled = false, want true")
		}
	})

	t.Run("defaults disabled", func(t *testing.T) {
		var cfg ModelConfig
		err := json.Unmarshal([]byte(`{
			"model_name": "plain-model",
			"model": "openai/gpt-5.4"
		}`), &cfg)
		if err != nil {
			t.Fatalf("Unmarshal() error = %v", err)
		}
		if cfg.Streaming.Enabled {
			t.Fatal("Streaming.Enabled = true, want false by default")
		}
	})

	t.Run("model streaming only has enabled", func(t *testing.T) {
		typ := reflect.TypeOf(ModelStreamingConfig{})
		if typ.NumField() != 1 {
			t.Fatalf("ModelStreamingConfig field count = %d, want 1", typ.NumField())
		}
		if _, ok := typ.FieldByName("Enabled"); !ok {
			t.Fatal("ModelStreamingConfig missing Enabled field")
		}
	})
}

func TestModelConfig_Validate(t *testing.T) {
	tests := []struct {
		name    string
		config  ModelConfig
		wantErr bool
	}{
		{
			name: "valid config",
			config: ModelConfig{
				ModelName: "test",
				Model:     "openai/gpt-4o",
			},
			wantErr: false,
		},
		{
			name: "valid provider sort",
			config: ModelConfig{
				ModelName:    "test",
				Model:        "openrouter/openai/gpt-4o",
				ProviderSort: "throughput",
			},
			wantErr: false,
		},
		{
			name: "invalid provider sort",
			config: ModelConfig{
				ModelName:    "test",
				Model:        "openrouter/openai/gpt-4o",
				ProviderSort: "fastest",
			},
			wantErr: true,
		},
		{
			name: "valid tool schema transform",
			config: ModelConfig{
				ModelName:           "test",
				Model:               "openai/gpt-4o",
				ToolSchemaTransform: "simple",
			},
			wantErr: false,
		},
		{
			name: "missing model_name",
			config: ModelConfig{
				Model: "openai/gpt-4o",
			},
			wantErr: true,
		},
		{
			name: "missing model",
			config: ModelConfig{
				ModelName: "test",
			},
			wantErr: true,
		},
		{
			name:    "empty config",
			config:  ModelConfig{},
			wantErr: true,
		},
		{
			name: "invalid tool schema transform",
			config: ModelConfig{
				ModelName:           "test",
				Model:               "openai/gpt-4o",
				ToolSchemaTransform: "invalid",
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.Validate()
			if (err != nil) != tt.wantErr {
				t.Errorf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestConfig_ValidateModelList(t *testing.T) {
	tests := []struct {
		name    string
		config  *Config
		wantErr bool
		errMsg  string // partial error message to check
	}{
		{
			name: "valid list",
			config: &Config{
				ModelList: []*ModelConfig{
					{ModelName: "test1", Model: "openai/gpt-4o"},
					{ModelName: "test2", Model: "anthropic/claude"},
				},
			},
			wantErr: false,
		},
		{
			name: "invalid entry",
			config: &Config{
				ModelList: []*ModelConfig{
					{ModelName: "test1", Model: "openai/gpt-4o"},
					{ModelName: "", Model: "anthropic/claude"}, // missing model_name
				},
			},
			wantErr: true,
			errMsg:  "model_name is required",
		},
		{
			name: "null entry",
			config: &Config{
				ModelList: []*ModelConfig{nil},
			},
			wantErr: true,
			errMsg:  "model entry is null",
		},
		{
			name: "empty list",
			config: &Config{
				ModelList: []*ModelConfig{},
			},
			wantErr: false,
		},
		{
			// Load balancing: multiple entries with same model_name are allowed
			name: "duplicate model_name for load balancing",
			config: &Config{
				ModelList: []*ModelConfig{},
			},
			wantErr: false, // Changed: duplicates are allowed for load balancing
		},
		{
			// Load balancing: non-adjacent entries with same model_name are also allowed
			name: "duplicate model_name non-adjacent for load balancing",
			config: &Config{
				ModelList: []*ModelConfig{
					{ModelName: "model-a", Model: "openai/gpt-4o"},
					{ModelName: "model-b", Model: "anthropic/claude"},
					{ModelName: "model-a", Model: "openai/gpt-4-turbo"},
				},
			},
			wantErr: false, // Changed: duplicates are allowed for load balancing
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.ValidateModelList()
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateModelList() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && tt.errMsg != "" {
				if !strings.Contains(err.Error(), tt.errMsg) {
					t.Errorf("ValidateModelList() error = %v, want error containing %q", err, tt.errMsg)
				}
			}
		})
	}
}

func TestModelConfig_RequestTimeoutParsing(t *testing.T) {
	jsonData := `{
		"model_name": "slow-local",
		"model": "openai/local-model",
		"api_base": "http://localhost:11434/v1",
		"request_timeout": 300
	}`

	var cfg ModelConfig
	if err := json.Unmarshal([]byte(jsonData), &cfg); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}

	if cfg.RequestTimeout != 300 {
		t.Fatalf("RequestTimeout = %d, want 300", cfg.RequestTimeout)
	}
}

func TestModelConfig_RequestTimeoutDefaultZeroValue(t *testing.T) {
	jsonData := `{
		"model_name": "default-timeout",
		"model": "openai/gpt-4o",
		"api_key": "test-key"
	}`

	var cfg ModelConfig
	if err := json.Unmarshal([]byte(jsonData), &cfg); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}

	if cfg.RequestTimeout != 0 {
		t.Fatalf("RequestTimeout = %d, want 0", cfg.RequestTimeout)
	}
}

func TestModelConfig_SamplingFieldsJSON(t *testing.T) {
	var unset ModelConfig
	if err := json.Unmarshal([]byte(`{"model_name":"m","model":"openai/gpt-4o"}`), &unset); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if unset.MaxTokens != 0 || unset.Temperature != nil || unset.ContextWindow != 0 {
		t.Fatalf("legacy entry must leave sampling fields unset, got %+v", unset)
	}
	data, err := json.Marshal(unset)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	for _, key := range []string{"max_tokens", "temperature", "context_window"} {
		if strings.Contains(string(data), `"`+key+`"`) {
			t.Errorf("unset %s must not be serialized: %s", key, data)
		}
	}

	var set ModelConfig
	raw := `{"model_name":"m","model":"openai/gpt-4o","max_tokens":4096,"temperature":0,"context_window":65536}`
	if err = json.Unmarshal([]byte(raw), &set); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if set.MaxTokens != 4096 || set.ContextWindow != 65536 {
		t.Fatalf("max_tokens/context_window = %d/%d", set.MaxTokens, set.ContextWindow)
	}
	if set.Temperature == nil || *set.Temperature != 0 {
		t.Fatalf("explicit temperature 0 must be kept distinct from unset, got %v", set.Temperature)
	}
	data, err = json.Marshal(set)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	if !strings.Contains(string(data), `"temperature":0`) {
		t.Errorf("explicit temperature 0 must be serialized: %s", data)
	}
}

func TestModelConfig_Validate_RejectsNegativeSampling(t *testing.T) {
	neg := -0.1
	tests := []struct {
		name string
		mc   ModelConfig
	}{
		{"max_tokens", ModelConfig{ModelName: "m", Model: "openai/gpt-4o", MaxTokens: -1}},
		{"context_window", ModelConfig{ModelName: "m", Model: "openai/gpt-4o", ContextWindow: -1}},
		{"temperature", ModelConfig{ModelName: "m", Model: "openai/gpt-4o", Temperature: &neg}},
	}
	for _, tt := range tests {
		if err := tt.mc.Validate(); err == nil || !strings.Contains(err.Error(), tt.name) {
			t.Errorf("Validate() with negative %s = %v, want error naming it", tt.name, err)
		}
	}
}

func TestAuxiliaryModels_ConfigShape(t *testing.T) {
	var d AgentDefaults
	if err := json.Unmarshal([]byte(`{"image_model":"legacy"}`), &d); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if got := d.GetImageModel(); got != "legacy" {
		t.Errorf("GetImageModel() without auxiliary = %q, want the legacy image_model", got)
	}
	data, err := json.Marshal(d)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	if strings.Contains(string(data), `"auxiliary"`) {
		t.Errorf("unset auxiliary must not be serialized: %s", data)
	}

	if err = json.Unmarshal([]byte(`{"auxiliary":{"vision":"v","compaction":"c","subagent":"s"}}`), &d); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if got := d.GetImageModel(); got != "v" {
		t.Errorf("GetImageModel() = %q, want auxiliary.vision to win over image_model", got)
	}
	if d.Auxiliary.Compaction != "c" {
		t.Errorf("auxiliary.compaction = %q, want c", d.Auxiliary.Compaction)
	}
	if d.Auxiliary.Subagent != "s" {
		t.Errorf("auxiliary.subagent = %q, want s", d.Auxiliary.Subagent)
	}
}

func TestAuxiliaryModels_SubagentRoundTrip(t *testing.T) {
	var d AgentDefaults
	if err := json.Unmarshal([]byte(`{"auxiliary":{"subagent":"s"}}`), &d); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	data, err := json.Marshal(d)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	if !strings.Contains(string(data), `"auxiliary":{"subagent":"s"}`) {
		t.Errorf("serialized auxiliary.subagent missing: %s", data)
	}
}

func TestAuxiliaryModels_RejectsUnknownSlot(t *testing.T) {
	data := []byte(`{"agents":{"defaults":{"auxiliary":{"compation":"typo"}}}}`)
	err := decodeJSONWithDiagnostics(data, &Config{}, "config")
	if err == nil || !strings.Contains(err.Error(), "compation") {
		t.Fatalf("decode error = %v, want the misspelled slot reported", err)
	}
}
