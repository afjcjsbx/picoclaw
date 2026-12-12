package config

import "testing"

func TestExecApprovalRiskThresholdNormalizes(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"":            "",
		"low":         "low",
		" MEDIUM ":    "medium",
		"High":        "high",
		"critical":    "critical",
		"not-a-level": "medium",
	}
	for input, want := range cases {
		cfg := ExecConfig{ApprovalRiskThreshold: input}
		if got := cfg.GetApprovalRiskThreshold(); got != want {
			t.Errorf("GetApprovalRiskThreshold(%q) = %q, want %q", input, got, want)
		}
	}
}
