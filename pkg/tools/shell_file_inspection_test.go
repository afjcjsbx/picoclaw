package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
	"github.com/afjcjsbx/picoclaw/pkg/tools/shellguard"
)

func TestIsPureFileInspection(t *testing.T) {
	cases := []struct {
		command string
		want    bool
	}{
		{"grep -rn foo .", true},
		{"cat file.txt", true},
		{"head -n 20 file.go", true},
		{"tail -20 file.go", true},
		{"sed -n '1,20p' file.go", true},
		{"find . -name '*.go'", true},
		{"cat file.go 2>/dev/null", true},
		{"cat a.txt | grep needle | head -5", true},
		{"/bin/cat file.txt", true},
		{"go test ./... | tail -20", false},
		{"go build ./... 2>&1 | head -40", false},
		{"echo hi | grep hi", false},
		{"sed -i 's/a/b/' file.txt", false},
		{"find . -delete", false},
		{"find . -exec sed -n '1p' {} \\;", false},
		{"cat file.txt > out.txt", false},
		{"cat file.txt >> out.txt", false},
		{"cat file.txt | xargs rm", false},
		{"grep foo $(printf x) file.txt", false},
		{"git status | head -5", false},
	}
	for _, tc := range cases {
		got := isPureFileInspection(shellguard.Analyze(tc.command))
		if got != tc.want {
			t.Errorf("isPureFileInspection(%q) = %v, want %v", tc.command, got, tc.want)
		}
	}
}

func newFileInspectionTool(t *testing.T, workspace, policy string) *ExecTool {
	t.Helper()
	cfg := &config.Config{}
	cfg.Tools.Exec.EnableDenyPatterns = true
	cfg.Tools.Exec.AllowRemote = true
	cfg.Tools.Exec.FileInspectionPolicy = policy
	tool, err := NewExecToolWithConfig(workspace, true, cfg)
	if err != nil {
		t.Fatalf("NewExecToolWithConfig(%q): %v", policy, err)
	}
	return tool
}

func TestExecFileInspectionPolicyWarnAppendsGuidance(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "sample.txt"), []byte("hello from file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Tools.Exec.EnableDenyPatterns = true
	cfg.Tools.Exec.AllowRemote = true
	tool, err := NewExecToolWithConfig(workspace, true, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := toolshared.WithToolContext(context.Background(), "cli", "test")

	res := tool.Execute(ctx, map[string]any{"action": "run", "command": "cat sample.txt"})
	if res.IsError {
		t.Fatalf("cat should still run in warn mode: %s", res.ForLLM)
	}
	if !strings.Contains(res.ForLLM, "hello from file") {
		t.Fatalf("command output missing: %s", res.ForLLM)
	}
	for _, want := range []string{"file inspection via exec", "read_file", "search_files"} {
		if !strings.Contains(res.ForLLM, want) {
			t.Fatalf("warn result missing %q:\n%s", want, res.ForLLM)
		}
	}

	// A legitimate build/test pipeline with a shell tail stage is untouched.
	res = tool.Execute(ctx, map[string]any{"action": "run", "command": "printf 'data\\n' | grep data"})
	if res.IsError {
		t.Fatalf("non-file pipeline failed: %s", res.ForLLM)
	}
	if strings.Contains(res.ForLLM, "file inspection via exec") {
		t.Fatalf("non-file pipeline received warning:\n%s", res.ForLLM)
	}
}

func TestExecFileInspectionPolicyBlockRejectsWithoutRunning(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "sample.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := newFileInspectionTool(t, workspace, config.ExecFileInspectionBlock)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "test")

	res := tool.Execute(ctx, map[string]any{"action": "run", "command": "cat sample.txt"})
	if !res.IsError || !strings.Contains(res.ForLLM, "blocked by file inspection policy") ||
		!strings.Contains(res.ForLLM, "read_file") {
		t.Fatalf("block result = %+v, want policy error with file-tool guidance", res)
	}
	if strings.Contains(res.ForLLM, "hello") {
		t.Fatalf("blocked command still executed and produced content: %s", res.ForLLM)
	}

	// go test | tail is not pure file inspection and must remain allowed.
	res = tool.Execute(ctx, map[string]any{"action": "run", "command": "printf 'ok\\n' | tail -1"})
	if res.IsError {
		t.Fatalf("build-style pipeline was blocked: %s", res.ForLLM)
	}
}

func TestExecFileInspectionPolicyAllowSuppressesWarning(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "sample.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := newFileInspectionTool(t, workspace, config.ExecFileInspectionAllow)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "test")
	res := tool.Execute(ctx, map[string]any{"action": "run", "command": "cat sample.txt"})
	if res.IsError {
		t.Fatalf("allow policy should run: %s", res.ForLLM)
	}
	if strings.Contains(res.ForLLM, "file inspection via exec") {
		t.Fatalf("allow policy unexpectedly warned:\n%s", res.ForLLM)
	}
}

func TestExecFileInspectionPolicyRejectsInvalidValue(t *testing.T) {
	cfg := &config.Config{}
	cfg.Tools.Exec.FileInspectionPolicy = "bogus"
	if _, err := NewExecToolWithConfig(t.TempDir(), false, cfg); err == nil {
		t.Fatal("invalid file_inspection_policy must fail tool construction")
	}
}

func TestParseExecFileInspectionPolicy(t *testing.T) {
	cases := map[string]string{
		"":        config.ExecFileInspectionWarn,
		"WARN":    config.ExecFileInspectionWarn,
		"allow":   config.ExecFileInspectionAllow,
		" BLOCK ": config.ExecFileInspectionBlock,
	}
	for input, want := range cases {
		got, err := config.ParseExecFileInspectionPolicy(input)
		if err != nil || got != want {
			t.Errorf("ParseExecFileInspectionPolicy(%q) = (%q, %v), want %q", input, got, err, want)
		}
	}
	if _, err := config.ParseExecFileInspectionPolicy("bogus"); err == nil {
		t.Fatal("invalid policy should return an error")
	}
}
