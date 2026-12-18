package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGoalConfigDefaultsAndJSON(t *testing.T) {
	cfg := DefaultConfig()
	g := cfg.Agents.Defaults.Goal
	if !g.GoalEnabled() {
		t.Fatal("GoalEnabled() default = false, want true")
	}
	if g.EffectiveMaxTurns() != 250 || g.EffectiveJudgeTimeoutSeconds() != 30 ||
		g.EffectiveJudgeMaxTokens() != 256 || g.EffectiveMaxGoalChars() != 1024 {
		t.Fatalf("goal defaults = %+v", g)
	}

	var d AgentDefaults
	if err := json.Unmarshal([]byte(`{"auxiliary":{"goal_judge":"cheap"}}`), &d); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if d.Auxiliary.GoalJudge != "cheap" {
		t.Fatalf("goal_judge = %q", d.Auxiliary.GoalJudge)
	}
	data, err := json.Marshal(AgentDefaults{})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	if strings.Contains(string(data), `"goal"`) {
		t.Fatalf("zero goal config should be omitted: %s", data)
	}

	var loaded struct {
		Agents AgentsConfig `json:"agents"`
	}
	if err := decodeJSONWithDiagnostics(
		[]byte(`{"agents":{"defaults":{"goal":{"enabled":false,"max_turns":7,"max_goal_chars":20}}}}`),
		&loaded,
		"config",
	); err != nil {
		t.Fatalf("decode goal config error = %v", err)
	}
	if loaded.Agents.Defaults.Goal.GoalEnabled() {
		t.Fatal("explicit enabled=false ignored")
	}
	if got := loaded.Agents.Defaults.Goal.EffectiveMaxTurns(); got != 7 {
		t.Fatalf("max_turns = %d, want 7", got)
	}
	if got := loaded.Agents.Defaults.Goal.EffectiveMaxGoalChars(); got != 64 {
		t.Fatalf("max_goal_chars = %d, want floor 64", got)
	}
}
