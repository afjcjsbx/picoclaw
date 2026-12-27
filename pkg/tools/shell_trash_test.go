package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestShellTool_BlocksTrashPaths(t *testing.T) {
	for _, restrict := range []bool{true, false} {
		t.Run("restrict="+map[bool]string{true: "true", false: "false"}[restrict], func(t *testing.T) {
			workspace := t.TempDir()
			if err := os.MkdirAll(filepath.Join(workspace, ".picoclaw-trash"), 0o755); err != nil {
				t.Fatal(err)
			}
			tool, err := newTestExecTool(workspace, restrict)
			if err != nil {
				t.Fatal(err)
			}
			blocked := []string{
				"cat .picoclaw-trash/secret.txt",
				"rm -rf .picoclaw-trash",
				"cd .picoclaw-trash && ls",
				"echo hi > .picoclaw-trash/out.txt",
				"cd .picoclaw* && ls",
				"ls .picoclaw*",
				"cp -r .picoclaw* leak/",
			}
			for _, command := range blocked {
				if got := tool.guardCommand(command, workspace); !strings.Contains(got, "blocked") {
					t.Errorf("command %q: got %q, want blocked", command, got)
				}
			}
			for _, command := range []string{"grep '.*' note.txt", "ls .picoclaw-other/note.txt"} {
				if got := tool.guardCommand(command, workspace); got != "" {
					t.Errorf("command %q: got %q, want allowed", command, got)
				}
			}
		})
	}
}

func TestShellTool_TrashBlockCannotBeDisabledOrAllowed(t *testing.T) {
	workspace := t.TempDir()
	cfg := &config.Config{}
	cfg.Tools.Exec.EnableDenyPatterns = false
	cfg.Tools.Exec.CustomAllowPatterns = []string{".*"}
	tool, err := NewExecToolWithConfig(workspace, false, cfg)
	if err != nil {
		t.Fatal(err)
	}
	got := tool.guardCommand("cat .picoclaw-trash/secret.txt", workspace)
	if !strings.Contains(got, "dangerous pattern") {
		t.Fatalf("trash access should hit the hardline guard, got %q", got)
	}
}

func TestShellTool_BlocksTrashSymlinkAndCwd(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX workspace AST test")
	}
	workspace := t.TempDir()
	trash := filepath.Join(workspace, ".picoclaw-trash")
	if err := os.MkdirAll(trash, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(trash, filepath.Join(workspace, "alias")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	for _, restrict := range []bool{true, false} {
		tool, err := newTestExecTool(workspace, restrict)
		if err != nil {
			t.Fatal(err)
		}
		for _, command := range []string{
			"cat alias/secret.txt",
			"cd alias && cat secret.txt",
			"ls alias",
			"cp -r alias leak/",
		} {
			if got := tool.guardCommand(command, workspace); !strings.Contains(got, "blocked") {
				t.Errorf("restrict=%v command %q: got %q, want blocked", restrict, command, got)
			}
		}
		for _, cwd := range []string{"alias", trash} {
			if _, err := tool.validateCwd(cwd); err == nil {
				t.Errorf("restrict=%v cwd %q should be rejected", restrict, cwd)
			}
		}
		result := tool.Execute(context.Background(), map[string]any{
			"action":  "run",
			"command": "echo hi",
			"cwd":     "alias",
		})
		if !result.IsError || !strings.Contains(result.ForLLM, "protected workspace trash") {
			t.Errorf("restrict=%v execute with trash cwd: got %+v", restrict, result)
		}
	}
}
