package shellguard

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckWorkspaceArithmeticBlocksEscapes(t *testing.T) {
	t.Parallel()

	policy, _, _ := testWorkspacePolicy(t)
	tests := []struct {
		name    string
		command string
		want    string
	}{
		{
			name:    "c-style loop absolute path",
			command: `for (( i = /etc/passwd; i < 1; i++ )); do true; done`,
		},
		{
			name:    "c-style loop quoted absolute path",
			command: `for (( i = "/etc/passwd"; i < 1; i++ )); do true; done`,
			want:    "path outside working dir",
		},
		{
			name:    "arithmetic command quoted absolute path",
			command: `for (( i = 0; i < 1; i++ )); do true; done; (( x = "/etc/passwd" ))`,
			want:    "path outside working dir",
		},
		{
			name:    "arithmetic command parent path",
			command: `for (( i = 0; i < 1; i++ )); do true; done; (( i = "../escape" ))`,
			want:    "path outside working dir",
		},
		{
			name:    "c-style loop home variable",
			command: `for (( i = $HOME; i < 1; i++ )); do true; done`,
			want:    "path outside working dir",
		},
		{
			name:    "c-style loop home override",
			command: `for (( HOME = 1; i < 1; i++ )); do true; done`,
			want:    "path environment override",
		},
		{
			name:    "arithmetic command pwd override",
			command: `(( PWD = 0 ))`,
			want:    "path environment override",
		},
		{
			name:    "arithmetic command oldpwd override",
			command: `(( OLDPWD += 1 ))`,
			want:    "path environment override",
		},
		{
			name:    "arithmetic command cdpath override",
			command: `(( CDPATH = 1 ))`,
			want:    "path environment override",
		},
		{
			name:    "loop body path check",
			command: `for (( i = 0; i < 1; i++ )); do cat /etc/passwd; done`,
			want:    "path outside working dir",
		},
		{
			name:    "command substitution in loop header",
			command: `for (( i = $(cat /etc/passwd); i < 1; i++ )); do true; done`,
			want:    "path outside working dir",
		},
		{
			name:    "command substitution in arithmetic command",
			command: `(( i = $(cat /etc/passwd) ))`,
			want:    "path outside working dir",
		},
		{
			name:    "loop redirect",
			command: `for (( i = 0; i < 1; i++ )); do true; done > /etc/x`,
			want:    "path outside working dir",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkWorkspaceTest(tc.command, policy)
			if err == nil {
				t.Fatalf("checkWorkspaceTest(%q) = nil, want workspace error", tc.command)
			}
			var workspaceErr *WorkspaceError
			if !errors.As(err, &workspaceErr) {
				t.Fatalf("checkWorkspaceTest(%q) = %T, want *WorkspaceError", tc.command, err)
			}
			if tc.want != "" && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("checkWorkspaceTest(%q) = %q, want %q", tc.command, err, tc.want)
			}
		})
	}
}

func TestCheckWorkspaceArithmeticAllowsSafeCommands(t *testing.T) {
	t.Parallel()

	policy, _, _ := testWorkspacePolicy(t)
	commands := []string{
		`for (( i = 0; i < 10; i++ )); do echo ok; done`,
		`for (( i = 0; i < 10; i = i + 2 )); do echo $i; done`,
		`(( i <<= 2 ))`,
		`(( i++ ))`,
		`(( i + 1 ))`,
		`(( HOME == 1 ))`,
		`(( i = i + 1 ))`,
		`for (( ; ; )); do break; done`,
		`v=$(( 1 + 2 )); echo $v`,
		`echo $((1+2))`,
		`let i=0; echo $i`,
		`X=1`,
	}

	for _, command := range commands {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			if err := checkWorkspaceTest(command, policy); err != nil {
				t.Fatalf("checkWorkspaceTest(%q) = %v, want nil", command, err)
			}
		})
	}
}

func TestCheckWorkspaceArithmeticProtectedOnly(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	protected := filepath.Join(root, "trash")
	policy := WorkspacePolicy{
		Cwd:           root,
		Home:          t.TempDir(),
		ProtectedOnly: true,
		ProtectedPath: func(path string) bool {
			return path == protected
		},
	}

	allowed := []string{
		`(( i = "/etc/passwd" ))`,
		`for (( i = "/etc/passwd"; i < 1; i++ )); do true; done`,
		`(( i = "../escape" ))`,
		`(( i = $HOME ))`,
		`for (( HOME = 1; i < 1; i++ )); do true; done`,
		`(( PWD = 0 ))`,
	}
	for _, command := range allowed {
		t.Run("allowed "+command, func(t *testing.T) {
			t.Parallel()
			if err := checkWorkspaceTest(command, policy); err != nil {
				t.Fatalf("checkWorkspaceTest(%q) = %v, want nil", command, err)
			}
		})
	}

	blocked := []string{
		`(( i = "` + protected + `" ))`,
		`for (( i = "` + protected + `"; i < 1; i++ )); do true; done`,
	}
	for _, command := range blocked {
		t.Run("blocked "+command, func(t *testing.T) {
			t.Parallel()
			err := checkWorkspaceTest(command, policy)
			if err == nil || !strings.Contains(err.Error(), "protected workspace trash") {
				t.Fatalf("checkWorkspaceTest(%q) = %v, want protected path error", command, err)
			}
		})
	}
}

func TestGuardArithmeticAssessmentsUnchanged(t *testing.T) {
	t.Parallel()

	guard := mustGuard(t, "medium")
	commands := []string{
		`for (( i = 0; i < 10; i++ )); do echo ok; done`,
		`for (( i = 0; i < 10; i = i + 2 )); do echo $i; done`,
		`for (( HOME = 1; i < 1; i++ )); do true; done`,
		`(( PWD = 0 ))`,
		`(( i <<= 2 ))`,
		`(( i++ ))`,
		`(( i + 1 ))`,
		`v=$(( 1 + 2 )); echo $v`,
		`X=1`,
	}
	for _, command := range commands {
		t.Run(command, func(t *testing.T) {
			t.Parallel()
			file, err := Parse(command)
			if err != nil {
				t.Fatalf("Parse(%q): %v", command, err)
			}
			assessment := guard.AssessFile(command, file, GuardContext{})
			if assessment.Verdict == VerdictUnknown {
				t.Fatalf("AssessFile(%q) verdict = Unknown, want unchanged known verdict", command)
			}
		})
	}

	const destructive = `for (( i = 0; i < 3; i++ )); do rm -rf / ; done`
	file, err := Parse(destructive)
	if err != nil {
		t.Fatalf("Parse(%q): %v", destructive, err)
	}
	assessment := guard.AssessFile(destructive, file, GuardContext{})

	baseFile, err := Parse("rm -rf /")
	if err != nil {
		t.Fatalf("Parse(rm -rf /): %v", err)
	}
	base := guard.AssessFile("rm -rf /", baseFile, GuardContext{})
	if assessment.Verdict != base.Verdict || assessment.Level != base.Level {
		t.Fatalf(
			"AssessFile(%q) = (%v, %v), want body assessment (%v, %v)",
			destructive, assessment.Level, assessment.Verdict, base.Level, base.Verdict,
		)
	}
	if assessment.Verdict != VerdictKnown || assessment.Level != RiskCritical {
		t.Fatalf(
			"AssessFile(%q) = (%v, %v), want (critical, known)",
			destructive, assessment.Level, assessment.Verdict,
		)
	}
}
