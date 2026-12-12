package config

import (
	"encoding/json"
	"testing"
)

func TestExecRiskOverridesDecode(t *testing.T) {
	t.Parallel()

	var cfg Config
	data := []byte(`{
		"tools": {
			"exec": {
				"risk_overrides": [
					{"pattern": "^gh\\b.*", "level": "allow"},
					{"pattern": "^gh\\s+repo\\s+delete\\b.*", "level": "block"},
					{"pattern": "^git\\s+push\\b.*", "level": "high"}
				]
			}
		}
	}`)
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}

	overrides := cfg.Tools.Exec.RiskOverrides
	if len(overrides) != 3 {
		t.Fatalf("RiskOverrides = %#v, want 3 entries", overrides)
	}
	if overrides[0].Pattern != `^gh\b.*` || overrides[0].Level != "allow" {
		t.Fatalf("first override = %#v", overrides[0])
	}
	if overrides[1].Level != "block" {
		t.Fatalf("second override = %#v", overrides[1])
	}
	if overrides[2].Level != "high" {
		t.Fatalf("third override = %#v", overrides[2])
	}
}

func TestExecRiskOverridesDefaultEmpty(t *testing.T) {
	t.Parallel()

	if got := DefaultConfig().Tools.Exec.RiskOverrides; len(got) != 0 {
		t.Fatalf("DefaultConfig().Tools.Exec.RiskOverrides = %#v, want empty", got)
	}
}
