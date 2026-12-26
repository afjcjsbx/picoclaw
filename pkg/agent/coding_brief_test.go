package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodingBriefInjectedForCodeWorkspace(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(workspace, "go.mod"),
		[]byte("module example.com/demo\n\ngo 1.24\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PICOCLAW_BUILTIN_SKILLS", t.TempDir())
	cb := NewContextBuilder(workspace)

	messages := cb.BuildMessagesFromPrompt(PromptBuildRequest{CurrentMessage: "fix the build"})
	if len(messages) == 0 {
		t.Fatal("no messages")
	}
	system := messages[0].Content
	for _, want := range []string{
		"## Coding workspace",
		"read_file",
		"search_files",
		"edit_file",
		"write_file",
		"`exec` for builds",
		"re-read the file",
	} {
		if !strings.Contains(system, want) {
			t.Fatalf("system prompt missing %q:\n%s", want, system)
		}
	}
}

func TestCodingBriefDetectsGitWorktreeFile(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, ".git"), []byte("gitdir: /tmp/elsewhere\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PICOCLAW_BUILTIN_SKILLS", t.TempDir())
	cb := NewContextBuilder(workspace)

	system := cb.BuildMessagesFromPrompt(PromptBuildRequest{CurrentMessage: "hello"})[0].Content
	if !strings.Contains(system, "## Coding workspace") {
		t.Fatalf("git worktree workspace missing coding brief:\n%s", system)
	}
}

func TestCodingBriefSkippedOutsideCodeWorkspace(t *testing.T) {
	workspace := t.TempDir()
	t.Setenv("PICOCLAW_BUILTIN_SKILLS", t.TempDir())
	cb := NewContextBuilder(workspace)

	system := cb.BuildMessagesFromPrompt(PromptBuildRequest{CurrentMessage: "hello"})[0].Content
	if strings.Contains(system, "## Coding workspace") {
		t.Fatalf("non-code workspace received coding brief:\n%s", system)
	}
}

func TestCodingBriefRespectsRestrictedTurnProfile(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "go.mod"), []byte("module example.com/demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PICOCLAW_BUILTIN_SKILLS", t.TempDir())
	cb := NewContextBuilder(workspace)

	system := cb.BuildMessagesFromPrompt(PromptBuildRequest{
		CurrentMessage: "hello",
		AllowedTools:   []string{"read_file"},
	})[0].Content
	if strings.Contains(system, "## Coding workspace") {
		t.Fatalf("restricted profile received coding brief naming unavailable tools:\n%s", system)
	}
}
