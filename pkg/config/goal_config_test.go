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
	if g.EffectiveMaxTurns() != 250 {
		t.Fatalf("goal defaults = %+v", g)
	}
	if got := (GoalConfig{MaxTurns: 5000}).EffectiveMaxTurns(); got != 1000 {
		t.Fatalf("max_turns cap = %d, want 1000", got)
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
		[]byte(`{"agents":{"defaults":{"goal":{"enabled":false,"max_turns":7}}}}`),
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
}
