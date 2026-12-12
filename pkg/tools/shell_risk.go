package tools

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/tools/shellguard"
)

// newRiskGuard builds the AST-based command classifier. It is controlled by
// risk_classifier_enabled (falling back to the deprecated
// enable_deny_patterns). Hardline and custom deny patterns still apply
// independently.
//
// An empty threshold means medium. Windows is skipped because the exec tool
// runs PowerShell there and the classifier's command table describes POSIX
// tools.
func newRiskGuard(
	threshold string,
	enabled bool,
	overrides []config.ExecRiskOverride,
) (*shellguard.Guard, error) {
	if !enabled || !posixShell {
		return nil, nil
	}

	compiled, err := compileRiskOverrides(overrides)
	if err != nil {
		return nil, err
	}
	return shellguard.NewGuardWithOverrides(threshold, compiled)
}

// compileRiskOverrides converts configuration entries into shellguard overrides,
// naming the failing entry in the error. The level accepts a risk level or the
// special actions "allow" and "block".
func compileRiskOverrides(overrides []config.ExecRiskOverride) ([]shellguard.RiskOverride, error) {
	if len(overrides) == 0 {
		return nil, nil
	}
	compiled := make([]shellguard.RiskOverride, 0, len(overrides))
	for _, override := range overrides {
		action := shellguard.OverrideLevel
		level := shellguard.RiskMedium
		switch strings.ToLower(strings.TrimSpace(override.Level)) {
		case "allow":
			action = shellguard.OverrideAllow
		case "block":
			action = shellguard.OverrideBlock
		default:
			parsed, err := shellguard.ParseRiskLevel(override.Level)
			if err != nil {
				return nil, fmt.Errorf(
					"tools.exec.risk_overrides level for %q: %w", override.Pattern, err,
				)
			}
			level = parsed
		}
		compiled = append(compiled, shellguard.RiskOverride{
			Pattern: override.Pattern,
			Level:   level,
			Action:  action,
		})
	}
	return compiled, nil
}

// ExecRiskAssessment is the subset of the AST risk evaluation that the
// approval gate needs before a command runs.
type ExecRiskAssessment struct {
	// Unknown marks a command the classifier cannot resolve: a dynamic command
	// name, an opaque shell, an unlisted command, or unparseable input.
	Unknown bool
	// Reject marks a command the exec tool blocks regardless of threshold, for
	// example a destructive command with a dynamic operand.
	Reject bool
	// Denied marks an unknown command that the hardline, custom deny or default
	// deny patterns block. It is only evaluated for unknown commands.
	Denied bool
	// Level is the classifier risk level. It is only meaningful when Unknown
	// and Reject are false.
	Level shellguard.RiskLevel
	// Reason explains why the classifier returned an unknown verdict.
	Reason string
}

// RiskAtLeast reports whether the classified command is at or above level.
// Unknown levels and invalid level names report false.
func (a ExecRiskAssessment) RiskAtLeast(level string) bool {
	threshold, err := shellguard.ParseRiskLevel(level)
	if err != nil {
		return false
	}
	return a.Level >= threshold
}

// AssessExecCommand classifies command with the same AST risk guard the exec
// tool uses. The boolean result is false when the classifier is inactive
// (Windows or enable_deny_patterns=false), in which case there is no unknown
// verdict.
//
// This helper exposes the risk layer and, for unknown commands, the deny
// layers (hardline, custom deny and default deny). The exec guard runs every
// layer again before execution and remains authoritative; the workspace
// boundary is not assessed here.
func AssessExecCommand(command string, cfg *config.Config) (ExecRiskAssessment, bool) {
	if cfg == nil || !cfg.Tools.Exec.IsRiskClassifierEnabled() || !posixShell {
		return ExecRiskAssessment{}, false
	}

	guard, err := newRiskGuard(cfg.Tools.Exec.RiskThreshold, true, cfg.Tools.Exec.RiskOverrides)
	if err != nil {
		return ExecRiskAssessment{}, false
	}

	commandAllow, commandDeny, err := compileCommandRules(cfg.Tools.Exec.CommandRules)
	if err != nil {
		return ExecRiskAssessment{}, false
	}
	lower := strings.ToLower(strings.TrimSpace(command))
	if patternsMatchAny(commandDeny, []string{lower}) {
		return ExecRiskAssessment{
			Reject: true,
			Denied: true,
			Reason: "command is denied by tools.exec.command_rules",
		}, true
	}
	if patternsMatchAny(commandAllow, []string{lower}) {
		return ExecRiskAssessment{}, true
	}

	analysis := shellguard.Analyze(command)
	assessment := guard.AssessFile(command, analysis.RiskFile)
	result := ExecRiskAssessment{
		Unknown: assessment.Verdict == shellguard.VerdictUnknown,
		Reject:  assessment.Verdict == shellguard.VerdictReject,
		Level:   assessment.Level,
		Reason:  assessment.Reason,
	}
	if result.Unknown && !result.Reject {
		result.Denied = execDenyPatternsBlock(command, cfg, analysis)
	}
	return result, true
}

// execDenyPatternsBlock reports whether the deny layers of the exec guard
// (hardline, custom deny, default deny) block command. It reuses the guard
// itself on a tool that carries only those layers, so the verdict cannot drift
// from execution. Keep the pattern sets in sync with NewExecToolWithConfig.
func execDenyPatternsBlock(command string, cfg *config.Config, analysis shellguard.Analysis) bool {
	execConfig := cfg.Tools.Exec
	customDeny, err := compilePatterns(execConfig.CustomDenyPatterns, regexp.Compile, "custom deny")
	if err != nil {
		return false
	}
	customAllow, err := compilePatterns(execConfig.CustomAllowPatterns, compileFullMatchPattern, "custom allow")
	if err != nil {
		return false
	}
	commandAllow, commandDeny, err := compileCommandRules(execConfig.CommandRules)
	if err != nil {
		return false
	}
	t := &ExecTool{
		blockOpaque: true,
		hardlineDenyPatterns: append(
			slices.Clone(hardlineDenyPatterns), selfProtectionHardlinePatterns()...,
		),
		customDenyPatterns:   customDeny,
		customAllowPatterns:  customAllow,
		commandAllowPatterns: commandAllow,
		commandDenyPatterns:  commandDeny,
	}
	return t.guardCommandWithAnalysis(command, "", analysis) != nil
}
