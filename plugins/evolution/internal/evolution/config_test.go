package evolution_test

import (
	"testing"

	"github.com/sipeed/picoclaw/plugins/evolution/internal/evolution"
)

func TestParseConfig_Defaults(t *testing.T) {
	cfg := evolution.ParseConfig(nil)
	if !cfg.Enabled {
		t.Fatal("expected enabled default")
	}
	if cfg.EffectiveMode() != "observe" {
		t.Fatalf("mode = %q, want observe", cfg.EffectiveMode())
	}
	if cfg.EffectiveMinTaskCount() != 2 || cfg.EffectiveMinSuccessRatio() != 0.7 {
		t.Fatalf("defaults = %d/%.2f", cfg.EffectiveMinTaskCount(), cfg.EffectiveMinSuccessRatio())
	}
	if cfg.RunsColdPathAutomatically() {
		t.Fatal("observe mode must not run the cold path automatically")
	}
}

func TestParseConfig_DraftModeAndSchedule(t *testing.T) {
	cfg := evolution.ParseConfig(map[string]string{
		"mode":              "draft",
		"cold_path_trigger": "scheduled",
		"cold_path_times":   " 09:30, 18:00 ,, ",
		"min_task_count":    "4",
		"min_success_ratio": "0.85",
	})
	if cfg.EffectiveMode() != "draft" {
		t.Fatalf("mode = %q, want draft", cfg.EffectiveMode())
	}
	if !cfg.RunsColdPathScheduled() {
		t.Fatal("expected scheduled cold path")
	}
	times := cfg.EffectiveColdPathTimes()
	if len(times) != 2 || times[0] != "09:30" || times[1] != "18:00" {
		t.Fatalf("times = %v", times)
	}
	if cfg.EffectiveMinTaskCount() != 4 || cfg.EffectiveMinSuccessRatio() != 0.85 {
		t.Fatalf("thresholds = %d/%.2f", cfg.EffectiveMinTaskCount(), cfg.EffectiveMinSuccessRatio())
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestParseConfig_InvalidRatioIsRejected(t *testing.T) {
	cfg := evolution.ParseConfig(map[string]string{"min_success_ratio": "not-a-number"})
	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate accepted a non-numeric min_success_ratio")
	}
}

func TestParseConfig_RejectsInvalidValues(t *testing.T) {
	for name, values := range map[string]map[string]string{
		"enabled":         {"enabled": "maybe"},
		"mode":            {"mode": "sometimes"},
		"trigger":         {"cold_path_trigger": "whenever"},
		"min_task_count":  {"min_task_count": "-5"},
		"min_success_nan": {"min_success_ratio": "NaN"},
		"min_success_inf": {"min_success_ratio": "+Inf"},
	} {
		cfg := evolution.ParseConfig(values)
		if err := cfg.Validate(); err == nil {
			t.Fatalf("%s: Validate accepted invalid config %v", name, values)
		}
	}
}

func TestParseConfig_AllowsZeroSuccessRatio(t *testing.T) {
	cfg := evolution.ParseConfig(map[string]string{"min_success_ratio": "0"})
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if cfg.EffectiveMinSuccessRatio() != 0 {
		t.Fatalf("ratio = %.2f, want 0", cfg.EffectiveMinSuccessRatio())
	}
}

func TestConfigValidateRejectsOutOfRangeRatio(t *testing.T) {
	cfg := evolution.ParseConfig(map[string]string{"min_success_ratio": "1.5"})
	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate accepted min_success_ratio above 1")
	}
}

func TestParseConfig_Disabled(t *testing.T) {
	cfg := evolution.ParseConfig(map[string]string{"enabled": "false", "mode": "apply"})
	if cfg.Enabled {
		t.Fatal("expected disabled")
	}
	if cfg.EffectiveMode() != "" || cfg.AutoAppliesDrafts() {
		t.Fatalf("disabled config must not be active: mode=%q", cfg.EffectiveMode())
	}
}

func TestParseLLMConfig(t *testing.T) {
	cfg := evolution.ParseLLMConfig(map[string]string{
		"llm_base_url":        "https://api.example.com/v1/",
		"llm_api_key":         "secret",
		"llm_model":           "model-x",
		"llm_timeout_seconds": "12",
	})
	if !cfg.Enabled() {
		t.Fatal("expected enabled LLM config")
	}
	if cfg.BaseURL != "https://api.example.com/v1/" || cfg.Model != "model-x" || cfg.Timeout != 12 {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestParseLLMConfig_Headers(t *testing.T) {
	cfg := evolution.ParseLLMConfig(map[string]string{
		"llm_headers": `{"x-opencode-session":"evolution","X-Custom":"value"}`,
	})
	if cfg.HeaderErr != "" || cfg.Headers["x-opencode-session"] != "evolution" || cfg.Headers["X-Custom"] != "value" {
		t.Fatalf("headers = %#v, err = %q", cfg.Headers, cfg.HeaderErr)
	}

	cfg = evolution.ParseLLMConfig(map[string]string{
		"llm_headers": "x-api-key=secret, X-Other: value",
	})
	if cfg.HeaderErr != "" || cfg.Headers["x-api-key"] != "secret" || cfg.Headers["X-Other"] != "value" {
		t.Fatalf("headers = %#v, err = %q", cfg.Headers, cfg.HeaderErr)
	}

	cfg = evolution.ParseLLMConfig(map[string]string{"llm_headers": "missing-separator"})
	if cfg.HeaderErr == "" {
		t.Fatal("expected invalid llm_headers error")
	}
}

func TestParseLLMConfig_Incomplete(t *testing.T) {
	cfg := evolution.ParseLLMConfig(map[string]string{"llm_base_url": "https://api.example.com/v1"})
	if cfg.Enabled() {
		t.Fatal("missing model must disable the LLM")
	}
}

func TestParseColdPathTimes(t *testing.T) {
	schedule, err := evolution.ParseColdPathTimes([]string{"09:30", "09:30", "07:05"})
	if err != nil {
		t.Fatalf("ParseColdPathTimes: %v", err)
	}
	if len(schedule) != 2 {
		t.Fatalf("schedule = %+v, want two entries", schedule)
	}
	if schedule[0].Hour != 7 || schedule[0].Minute != 5 {
		t.Fatalf("first = %+v, want 07:05", schedule[0])
	}
	if schedule[1].Hour != 9 || schedule[1].Minute != 30 {
		t.Fatalf("second = %+v, want 09:30", schedule[1])
	}
	for _, value := range []string{"bad", "25:00", "12:60", "12"} {
		if _, err := evolution.ParseColdPathTimes([]string{value}); err == nil {
			t.Fatalf("ParseColdPathTimes(%q) accepted an invalid time", value)
		}
	}
}

func TestConfigValidateRejectsInvalidSchedule(t *testing.T) {
	cfg := evolution.ParseConfig(map[string]string{
		"mode":              "draft",
		"cold_path_trigger": "scheduled",
		"cold_path_times":   "25:00",
	})
	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate accepted an invalid cold_path_times entry")
	}
}

func TestParseConfig_ReviewCadence(t *testing.T) {
	cfg := evolution.ParseConfig(map[string]string{
		"review_every_turns":      "12",
		"review_every_tool_calls": "24",
		"min_idle_minutes":        "7",
		"interval_hours":          "48",
	})
	if cfg.ReviewEveryTurns != 12 || cfg.ReviewEveryToolCalls != 24 ||
		cfg.MinIdleMinutes != 7 || cfg.IntervalHours != 48 {
		t.Fatalf("cadence = %+v", cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestParseConfig_ReviewCadenceDefaults(t *testing.T) {
	cfg := evolution.ParseConfig(nil)
	if cfg.ReviewEveryTurns != 10 || cfg.ReviewEveryToolCalls != 10 ||
		cfg.MinIdleMinutes != 15 || cfg.IntervalHours != 24 {
		t.Fatalf("cadence defaults = %+v", cfg)
	}
}

func TestParseConfig_ReviewCadenceAllowsZero(t *testing.T) {
	cfg := evolution.ParseConfig(map[string]string{
		"review_every_turns":      "0",
		"review_every_tool_calls": "0",
		"min_idle_minutes":        "0",
		"interval_hours":          "0",
	})
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if cfg.ReviewEveryTurns != 0 || cfg.ReviewEveryToolCalls != 0 ||
		cfg.MinIdleMinutes != 0 || cfg.IntervalHours != 0 {
		t.Fatalf("cadence = %+v", cfg)
	}
}

func TestParseConfig_RejectsNegativeCadence(t *testing.T) {
	for name, values := range map[string]map[string]string{
		"turns":    {"review_every_turns": "-1"},
		"tools":    {"review_every_tool_calls": "-1"},
		"idle":     {"min_idle_minutes": "-1"},
		"interval": {"interval_hours": "-1"},
	} {
		cfg := evolution.ParseConfig(values)
		if err := cfg.Validate(); err == nil {
			t.Fatalf("%s: Validate accepted negative cadence %v", name, values)
		}
	}
}
