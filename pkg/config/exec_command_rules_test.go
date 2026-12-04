package config

import (
	"encoding/json"
	"testing"
)

func boolPtr(v bool) *bool { return &v }

func TestExecCommandRulesDecode(t *testing.T) {
	t.Parallel()

	var cfg Config
	data := []byte(`{
		"tools": {
			"exec": {
				"command_rules": [
					{"pattern": "^gh\\b.*", "action": "allow"},
					{"pattern": "^gh\\s+repo\\s+delete\\b.*", "action": "deny"}
				],
				"default_deny_enabled": false,
				"risk_classifier_enabled": true
			}
		}
	}`)
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}

	rules := cfg.Tools.Exec.CommandRules
	if len(rules) != 2 {
		t.Fatalf("CommandRules = %#v, want 2 entries", rules)
	}
	if rules[0].Action != "allow" || rules[1].Action != "deny" {
		t.Fatalf("CommandRules = %#v", rules)
	}
	if cfg.Tools.Exec.IsDefaultDenyEnabled() {
		t.Fatal("default deny should be disabled")
	}
	if !cfg.Tools.Exec.IsRiskClassifierEnabled() {
		t.Fatal("risk classifier should be enabled")
	}
}

func TestExecToggleFallbackToLegacy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		exec        ExecConfig
		wantDefault bool
		wantRisk    bool
	}{
		{
			name:        "legacy false disables both",
			exec:        ExecConfig{EnableDenyPatterns: false},
			wantDefault: false,
			wantRisk:    false,
		},
		{
			name:        "legacy true enables both",
			exec:        ExecConfig{EnableDenyPatterns: true},
			wantDefault: true,
			wantRisk:    true,
		},
		{
			name: "specific toggles override legacy",
			exec: ExecConfig{
				EnableDenyPatterns:    false,
				DefaultDenyEnabled:    boolPtr(true),
				RiskClassifierEnabled: boolPtr(false),
			},
			wantDefault: true,
			wantRisk:    false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.exec.IsDefaultDenyEnabled(); got != tt.wantDefault {
				t.Fatalf("IsDefaultDenyEnabled = %v, want %v", got, tt.wantDefault)
			}
			if got := tt.exec.IsRiskClassifierEnabled(); got != tt.wantRisk {
				t.Fatalf("IsRiskClassifierEnabled = %v, want %v", got, tt.wantRisk)
			}
		})
	}
}
