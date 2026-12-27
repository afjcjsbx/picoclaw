package tools

import (
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func commandRulesConfig(rules ...config.ExecCommandRule) *config.Config {
	cfg := &config.Config{}
	cfg.Tools.Exec.EnableDenyPatterns = true
	cfg.Tools.Exec.CommandRules = rules
	return cfg
}

func TestCommandRulesAllowUnknownCommand(t *testing.T) {
	t.Parallel()

	cfg := commandRulesConfig(config.ExecCommandRule{Pattern: `^gh\b.*`, Action: "allow"})
	tool, err := NewExecToolWithConfig(t.TempDir(), false, cfg)
	if err != nil {
		t.Fatalf("NewExecToolWithConfig: %v", err)
	}

	if got := tool.guardCommand("gh api repos/x/y", t.TempDir()); got != "" {
		t.Fatalf("guardCommand = %q, want empty", got)
	}
	assessment, active := AssessExecCommand("gh api repos/x/y", cfg)
	if !active || assessment.Unknown || assessment.Reject {
		t.Fatalf("assessment = %#v active=%v, want known and allowed", assessment, active)
	}
}

func TestCommandRulesDenyCommand(t *testing.T) {
	t.Parallel()

	cfg := commandRulesConfig(config.ExecCommandRule{
		Pattern: `^gh\s+repo\s+delete\b.*`, Action: "deny",
	})
	tool, err := NewExecToolWithConfig(t.TempDir(), false, cfg)
	if err != nil {
		t.Fatalf("NewExecToolWithConfig: %v", err)
	}

	if got := tool.guardCommand("gh repo delete x", t.TempDir()); !strings.Contains(got, "dangerous pattern") {
		t.Fatalf("guardCommand = %q, want a dangerous-pattern rejection", got)
	}
}

func TestCommandRulesDenyWinsOverAllow(t *testing.T) {
	t.Parallel()

	cfg := commandRulesConfig(
		config.ExecCommandRule{Pattern: `^gh\b.*`, Action: "allow"},
		config.ExecCommandRule{Pattern: `^gh\s+repo\s+delete\b.*`, Action: "deny"},
	)
	tool, err := NewExecToolWithConfig(t.TempDir(), false, cfg)
	if err != nil {
		t.Fatalf("NewExecToolWithConfig: %v", err)
	}

	if got := tool.guardCommand("gh repo delete x", t.TempDir()); got == "" {
		t.Fatal("deny must win over allow")
	}
	if got := tool.guardCommand("gh pr list", t.TempDir()); got != "" {
		t.Fatalf("allow must still apply to other gh commands, got %q", got)
	}
}

func TestCommandRulesAllowExemptsDefaultDeny(t *testing.T) {
	t.Parallel()

	cfg := commandRulesConfig(config.ExecCommandRule{
		Pattern: `^echo \$\(date\)$`, Action: "allow",
	})
	tool, err := NewExecToolWithConfig(t.TempDir(), false, cfg)
	if err != nil {
		t.Fatalf("NewExecToolWithConfig: %v", err)
	}

	if got := tool.guardCommand("echo $(date)", t.TempDir()); got != "" {
		t.Fatalf("guardCommand = %q, want the allow rule to exempt the default deny set", got)
	}
}

func TestLegacyCustomAllowDoesNotExemptRisk(t *testing.T) {
	t.Parallel()

	cfg := commandRulesConfig()
	cfg.Tools.Exec.CustomAllowPatterns = []string{`^chmod \+x script\.sh$`}
	tool, err := NewExecToolWithConfig(t.TempDir(), false, cfg)
	if err != nil {
		t.Fatalf("NewExecToolWithConfig: %v", err)
	}

	if got := tool.guardCommand("chmod +x script.sh", t.TempDir()); !strings.Contains(got, "risk classifier") {
		t.Fatalf("guardCommand = %q, want the risk classifier to still reject", got)
	}
}

func TestCommandRulesInvalidAction(t *testing.T) {
	t.Parallel()

	cfg := commandRulesConfig(config.ExecCommandRule{Pattern: "^gh$", Action: "maybe"})
	if _, err := NewExecToolWithConfig(t.TempDir(), false, cfg); err == nil {
		t.Fatal("expected an error for an invalid action")
	}
}
