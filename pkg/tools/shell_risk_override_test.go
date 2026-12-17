package tools

import (
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestAssessExecCommandRiskOverrides(t *testing.T) {
	t.Parallel()
	if !posixShell {
		t.Skip("risk classifier is POSIX-only")
	}

	cfg := &config.Config{}
	cfg.Tools.Exec.EnableDenyPatterns = true
	cfg.Tools.Exec.RiskOverrides = []config.ExecRiskOverride{
		{Pattern: `^gh\b.*`, Level: "allow"},
		{Pattern: `^gh\s+repo\s+delete\b.*`, Level: "block"},
	}

	t.Run("allow resolves an unknown command", func(t *testing.T) {
		t.Parallel()
		assessment, active := AssessExecCommand("gh api repos/x/y", cfg)
		if !active {
			t.Fatal("classifier should be active")
		}
		if assessment.Unknown || assessment.Reject || assessment.Denied {
			t.Fatalf("assessment = %#v, want known and allowed", assessment)
		}
	})

	t.Run("block rejects the command", func(t *testing.T) {
		t.Parallel()
		assessment, active := AssessExecCommand("gh repo delete x", cfg)
		if !active {
			t.Fatal("classifier should be active")
		}
		if !assessment.Reject {
			t.Fatalf("assessment = %#v, want reject", assessment)
		}
	})

	t.Run("invalid level fails config validation", func(t *testing.T) {
		t.Parallel()
		bad := &config.Config{}
		bad.Tools.Exec.EnableDenyPatterns = true
		bad.Tools.Exec.RiskOverrides = []config.ExecRiskOverride{
			{Pattern: "^gh$", Level: "sometimes"},
		}
		if _, active := AssessExecCommand("gh", bad); active {
			t.Fatal("invalid override level should disable the classifier")
		}
	})
}
