package evolution

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Config is the plugin-local evolution configuration. It mirrors the semantics
// of the former core config block but is decoded from the plugin entry's
// string map, so the core never needs an evolution config type.
type Config struct {
	Enabled         bool
	Mode            string
	MinTaskCount    int
	MinSuccessRatio float64
	ColdPathTrigger string
	ColdPathTimes   []string

	// Cadence for the after_turn trigger. The cold path waits for enough
	// turns or tool calls, then for the workspace to stay idle, and never
	// more often than IntervalHours. Zero disables a threshold.
	ReviewEveryTurns     int
	ReviewEveryToolCalls int
	MinIdleMinutes       int
	IntervalHours        int

	// MaxInputChars bounds the characters sent to the LLM per evolution
	// request. Zero disables the bound.
	MaxInputChars int
	// MaxCallsPerRun bounds LLM calls in one cold path. Zero disables the cap.
	MaxCallsPerRun int
	// SkipWhenBusy makes a cold path fall back to heuristics while another
	// cold path is already waiting on the LLM.
	SkipWhenBusy bool

	parseErr error
}

// DefaultConfig returns the plugin defaults: enabled for recording once the
// plugin itself is explicitly enabled, observe-only, and no automatic cold path.
func DefaultConfig() Config {
	return Config{
		Enabled:              true,
		Mode:                 "observe",
		MinTaskCount:         2,
		MinSuccessRatio:      0.7,
		ColdPathTrigger:      "after_turn",
		ReviewEveryTurns:     10,
		ReviewEveryToolCalls: 10,
		MinIdleMinutes:       15,
		IntervalHours:        24,
		MaxInputChars:        64_000,
		MaxCallsPerRun:       64,
		SkipWhenBusy:         true,
	}
}

// ParseConfig decodes the string map supplied by the host in hook.hello.
// Unknown keys are ignored so the plugin stays forward-compatible. Values that
// are present but invalid are reported by Validate instead of being silently
// replaced with defaults.
func ParseConfig(values map[string]string) Config {
	cfg := DefaultConfig()
	if values == nil {
		return cfg
	}
	setErr := func(format string, args ...any) {
		if cfg.parseErr == nil {
			cfg.parseErr = fmt.Errorf(format, args...)
		}
	}
	if raw, ok := values["enabled"]; ok {
		raw = strings.TrimSpace(raw)
		if raw != "" {
			parsed, err := strconv.ParseBool(raw)
			if err != nil {
				setErr("enabled must be a boolean: %q", raw)
			} else {
				cfg.Enabled = parsed
			}
		}
	}
	if raw, ok := values["mode"]; ok {
		raw = strings.ToLower(strings.TrimSpace(raw))
		if raw != "" {
			switch raw {
			case "observe", "draft", "apply":
				cfg.Mode = raw
			default:
				setErr("mode must be observe, draft, or apply: %q", raw)
			}
		}
	}
	if raw, ok := values["min_task_count"]; ok {
		raw = strings.TrimSpace(raw)
		if raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed <= 0 {
				setErr("min_task_count must be a positive integer: %q", raw)
			} else {
				cfg.MinTaskCount = parsed
			}
		}
	}
	if raw, ok := values["min_success_ratio"]; ok {
		raw = strings.TrimSpace(raw)
		if raw != "" {
			parsed, err := strconv.ParseFloat(raw, 64)
			if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
				setErr("min_success_ratio must be a number between 0 and 1: %q", raw)
			} else {
				cfg.MinSuccessRatio = parsed
			}
		}
	}
	if raw, ok := values["cold_path_trigger"]; ok {
		raw = strings.ToLower(strings.TrimSpace(raw))
		if raw != "" {
			switch raw {
			case "after_turn", "scheduled", "manual", "none", "off":
				cfg.ColdPathTrigger = raw
			default:
				setErr("cold_path_trigger must be after_turn, scheduled, or manual: %q", raw)
			}
		}
	}
	if raw, ok := values["cold_path_times"]; ok {
		cfg.ColdPathTimes = parseCSV(raw)
	}
	if raw, ok := values["review_every_turns"]; ok {
		cfg.ReviewEveryTurns = parseIntField(raw, "review_every_turns", setErr, cfg.ReviewEveryTurns)
	}
	if raw, ok := values["review_every_tool_calls"]; ok {
		cfg.ReviewEveryToolCalls = parseIntField(raw, "review_every_tool_calls", setErr, cfg.ReviewEveryToolCalls)
	}
	if raw, ok := values["min_idle_minutes"]; ok {
		cfg.MinIdleMinutes = parseIntField(raw, "min_idle_minutes", setErr, cfg.MinIdleMinutes)
	}
	if raw, ok := values["interval_hours"]; ok {
		cfg.IntervalHours = parseIntField(raw, "interval_hours", setErr, cfg.IntervalHours)
	}
	if raw, ok := values["max_input_chars"]; ok {
		cfg.MaxInputChars = parseIntField(raw, "max_input_chars", setErr, cfg.MaxInputChars)
	}
	if raw, ok := values["max_calls_per_run"]; ok {
		cfg.MaxCallsPerRun = parseIntField(raw, "max_calls_per_run", setErr, cfg.MaxCallsPerRun)
	}
	if raw, ok := values["skip_when_busy"]; ok {
		raw = strings.TrimSpace(raw)
		if raw != "" {
			parsed, err := strconv.ParseBool(raw)
			if err != nil {
				setErr("skip_when_busy must be a boolean: %q", raw)
			} else {
				cfg.SkipWhenBusy = parsed
			}
		}
	}
	return cfg
}

func parseIntField(raw, name string, setErr func(string, ...any), current int) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return current
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil {
		setErr("%s must be an integer: %q", name, raw)
		return current
	}
	return parsed
}

func parseCSV(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// Validate reports whether the configuration can run. It is intentionally
// permissive: evolution is best-effort and must never break the agent turn.
func (c Config) Validate() error {
	if c.parseErr != nil {
		return c.parseErr
	}
	if c.MinTaskCount < 0 {
		return fmt.Errorf("min_task_count must not be negative")
	}
	if math.IsNaN(c.MinSuccessRatio) || math.IsInf(c.MinSuccessRatio, 0) ||
		c.MinSuccessRatio < 0 || c.MinSuccessRatio > 1 {
		return fmt.Errorf("min_success_ratio must be between 0 and 1")
	}
	if c.ColdPathTriggerMode() == "scheduled" {
		times := c.EffectiveColdPathTimes()
		if len(times) == 0 {
			return fmt.Errorf("scheduled cold path requires at least one cold_path_times entry")
		}
		if _, err := ParseColdPathTimes(times); err != nil {
			return err
		}
	}
	return nil
}

func (c Config) EffectiveMode() string {
	if !c.Enabled {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(c.Mode)) {
	case "draft":
		return "draft"
	case "apply":
		return "apply"
	case "", "observe":
		return "observe"
	default:
		return "observe"
	}
}

func (c Config) RunsColdPathAutomatically() bool {
	return c.RunsColdPathAfterTurn() || c.RunsColdPathScheduled()
}

func (c Config) ColdPathTriggerMode() string {
	if c.EffectiveMode() != "draft" && c.EffectiveMode() != "apply" {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(c.ColdPathTrigger)) {
	case "", "after_turn":
		return "after_turn"
	case "scheduled":
		return "scheduled"
	case "manual", "none", "off":
		return "manual"
	default:
		return "after_turn"
	}
}

func (c Config) RunsColdPathAfterTurn() bool {
	return c.ColdPathTriggerMode() == "after_turn"
}

func (c Config) RunsColdPathScheduled() bool {
	return c.ColdPathTriggerMode() == "scheduled"
}

func (c Config) EffectiveMinTaskCount() int {
	if c.MinTaskCount > 0 {
		return c.MinTaskCount
	}
	return 2
}

func (c Config) EffectiveMinSuccessRatio() float64 {
	if c.MinSuccessRatio >= 0 && c.MinSuccessRatio <= 1 &&
		!math.IsNaN(c.MinSuccessRatio) && !math.IsInf(c.MinSuccessRatio, 0) {
		return c.MinSuccessRatio
	}
	return 0.7
}

func (c Config) EffectiveReviewEveryTurns() int {
	return max(0, c.ReviewEveryTurns)
}

func (c Config) EffectiveReviewEveryToolCalls() int {
	return max(0, c.ReviewEveryToolCalls)
}

func (c Config) EffectiveMinIdleMinutes() int {
	return max(0, c.MinIdleMinutes)
}

func (c Config) EffectiveIntervalHours() int {
	return max(0, c.IntervalHours)
}

func (c Config) EffectiveMaxInputChars() int {
	return max(0, c.MaxInputChars)
}

func (c Config) EffectiveMaxCallsPerRun() int {
	return max(0, c.MaxCallsPerRun)
}

func (c Config) EffectiveColdPathTimes() []string {
	out := make([]string, 0, len(c.ColdPathTimes))
	for _, value := range c.ColdPathTimes {
		value = strings.TrimSpace(value)
		if value != "" {
			out = append(out, value)
		}
	}
	return out
}

func (c Config) AutoAppliesDrafts() bool {
	return c.EffectiveMode() == "apply"
}

// ColdPathTime is one local-time HH:MM slot for the scheduled cold path.
type ColdPathTime struct {
	Hour   int
	Minute int
}

// ParseColdPathTimes parses and validates HH:MM cold_path_times entries. It
// rejects invalid values instead of silently dropping them, so a misconfigured
// schedule fails the hook handshake rather than running at unexpected times.
func ParseColdPathTimes(values []string) ([]ColdPathTime, error) {
	out := make([]ColdPathTime, 0, len(values))
	seen := make(map[ColdPathTime]struct{}, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			continue
		}
		parts := strings.Split(trimmed, ":")
		if len(parts) != 2 {
			return nil, fmt.Errorf("invalid cold_path_times entry %q: want HH:MM", trimmed)
		}
		hour, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil || hour < 0 || hour > 23 {
			return nil, fmt.Errorf("invalid cold_path_times entry %q: hour must be 00-23", trimmed)
		}
		minute, err := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err != nil || minute < 0 || minute > 59 {
			return nil, fmt.Errorf("invalid cold_path_times entry %q: minute must be 00-59", trimmed)
		}
		item := ColdPathTime{Hour: hour, Minute: minute}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Hour != out[j].Hour {
			return out[i].Hour < out[j].Hour
		}
		return out[i].Minute < out[j].Minute
	})
	return out, nil
}

// LLMConfig describes the optional OpenAI-compatible endpoint used for better
// clustering, success judging, and draft generation. When it is incomplete the
// runtime falls back to the heuristic implementations.
type LLMConfig struct {
	BaseURL    string
	APIKey     string
	APIKeyFile string
	Model      string
	Timeout    int // seconds; zero uses the client default
	Headers    map[string]string
	HeaderErr  string
}

func ParseLLMConfig(values map[string]string) LLMConfig {
	cfg := LLMConfig{}
	if values == nil {
		return cfg
	}
	cfg.BaseURL = strings.TrimSpace(values["llm_base_url"])
	cfg.APIKey = strings.TrimSpace(values["llm_api_key"])
	cfg.APIKeyFile = strings.TrimSpace(values["llm_api_key_file"])
	cfg.Model = strings.TrimSpace(values["llm_model"])
	if raw, ok := values["llm_timeout_seconds"]; ok {
		if parsed, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && parsed > 0 {
			cfg.Timeout = parsed
		}
	}
	if raw, ok := values["llm_headers"]; ok {
		headers, err := parseLLMHeaders(raw)
		if err != nil {
			cfg.HeaderErr = err.Error()
		} else {
			cfg.Headers = headers
		}
	}
	return cfg
}

func parseLLMHeaders(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	headers := map[string]string{}
	if strings.HasPrefix(raw, "{") {
		if err := json.Unmarshal([]byte(raw), &headers); err != nil {
			return nil, fmt.Errorf("llm_headers must be a JSON object of string values: %w", err)
		}
		return headers, nil
	}
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\n'
	}) {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, value, ok := strings.Cut(part, ":")
		if !ok {
			key, value, ok = strings.Cut(part, "=")
		}
		if !ok {
			return nil, fmt.Errorf("llm_headers entry %q must be key:value or key=value", part)
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key == "" || value == "" {
			return nil, fmt.Errorf("llm_headers entry %q has an empty key or value", part)
		}
		headers[key] = value
	}
	if len(headers) == 0 {
		return nil, nil
	}
	return headers, nil
}

func (c LLMConfig) Enabled() bool {
	return c.BaseURL != "" && c.Model != ""
}
