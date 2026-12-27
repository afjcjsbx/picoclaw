package shellguard

import (
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

func mustParse(t *testing.T, command string) *syntax.File {
	t.Helper()
	file, err := Parse(command)
	if err != nil {
		t.Fatalf("Parse(%q): %v", command, err)
	}
	return file
}

func mustOverrideGuard(t *testing.T, threshold string, overrides []RiskOverride) *Guard {
	t.Helper()
	guard, err := NewGuardWithOverrides(threshold, overrides)
	if err != nil {
		t.Fatalf("NewGuardWithOverrides: %v", err)
	}
	return guard
}

func assessCommand(t *testing.T, guard *Guard, command string) Assessment {
	t.Helper()
	file, err := Parse(command)
	if err != nil {
		t.Fatalf("Parse(%q): %v", command, err)
	}
	return guard.AssessFile(command, file, GuardContext{})
}

func TestGuardRiskOverrides(t *testing.T) {
	t.Parallel()

	guard := mustOverrideGuard(t, "medium", []RiskOverride{
		{Pattern: `^gh\b.*`, Level: RiskMedium, Action: OverrideAllow},
		{Pattern: `^gh\s+repo\s+delete\b.*`, Level: RiskCritical, Action: OverrideBlock},
		{Pattern: `^git\s+push\b.*`, Level: RiskCritical, Action: OverrideLevel},
	})

	tests := []struct {
		name        string
		command     string
		wantLevel   RiskLevel
		wantVerdict Verdict
	}{
		{name: "allow makes unknown known", command: "gh api repos/x/y", wantLevel: RiskLow, wantVerdict: VerdictKnown},
		{name: "block beats allow", command: "gh repo delete x", wantLevel: RiskCritical, wantVerdict: VerdictReject},
		{
			name:        "level raises known command",
			command:     "git push origin main",
			wantLevel:   RiskCritical,
			wantVerdict: VerdictKnown,
		},
		{name: "built-in table still applies", command: "ls -la", wantLevel: RiskLow, wantVerdict: VerdictKnown},
		{name: "unknown stays unknown", command: "unknowncmd", wantLevel: RiskCritical, wantVerdict: VerdictUnknown},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := assessCommand(t, guard, tt.command)
			if got.Level != tt.wantLevel || got.Verdict != tt.wantVerdict {
				t.Fatalf("AssessFile(%q) = level %v verdict %v, want level %v verdict %v",
					tt.command, got.Level, got.Verdict, tt.wantLevel, tt.wantVerdict)
			}
		})
	}
}

func TestGuardRiskOverrideIsFullMatch(t *testing.T) {
	t.Parallel()

	guard := mustOverrideGuard(t, "medium", []RiskOverride{
		{Pattern: `^gh$`, Level: RiskMedium, Action: OverrideAllow},
	})

	if got := assessCommand(t, guard, "gh api"); got.Verdict != VerdictUnknown {
		t.Fatalf("bare pattern must not match %q, got verdict %v", "gh api", got.Verdict)
	}
	if got := assessCommand(t, guard, "gh"); got.Verdict != VerdictKnown {
		t.Fatalf("bare pattern must match %q, got verdict %v", "gh", got.Verdict)
	}
}

func TestGuardRiskOverrideBlockBeatsThreshold(t *testing.T) {
	t.Parallel()

	guard := mustOverrideGuard(t, "critical", []RiskOverride{
		{Pattern: `^gh\s+repo\s+delete\b.*`, Level: RiskCritical, Action: OverrideBlock},
	})

	if got := guard.Check("gh repo delete x", mustParse(t, "gh repo delete x"), GuardContext{}); got == nil {
		t.Fatal("block override must reject even when the threshold is critical")
	}
}

func TestGuardRiskOverrideInvalidPatterns(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		overrides []RiskOverride
	}{
		{name: "empty pattern", overrides: []RiskOverride{{Pattern: "  ", Level: RiskLow}}},
		{name: "invalid regex", overrides: []RiskOverride{{Pattern: "([", Level: RiskLow}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := NewGuardWithOverrides("medium", tt.overrides); err == nil {
				t.Fatal("expected an error for an invalid override")
			}
		})
	}
}
