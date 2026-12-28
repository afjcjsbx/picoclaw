package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWorkspaceContextFilesSkipEscapingSymlinks(t *testing.T) {
	workspace := t.TempDir()
	outside := t.TempDir()
	secret := "SECRET-OUTSIDE-WORKSPACE"
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte(secret), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, "memory"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"AGENT.md", "SOUL.md", "USER.md", "IDENTITY.md", "memory/MEMORY.md"} {
		if err := os.Symlink(outsideFile, filepath.Join(workspace, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	cb := NewContextBuilder(workspace)
	notePath := cb.memory.dailyNotePath(time.Now())
	if err := os.MkdirAll(filepath.Dir(notePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, notePath); err != nil {
		t.Fatal(err)
	}

	definition := cb.LoadAgentDefinition()
	if definition.Agent != nil || definition.Soul != nil || definition.User != nil {
		t.Fatalf("escaping symlinks must be skipped: %+v", definition)
	}
	for name, content := range map[string]string{
		"bootstrap": cb.LoadBootstrapFiles(),
		"memory":    cb.memory.Snapshot(),
		"prompt": cb.BuildMessagesFromPrompt(
			PromptBuildRequest{SessionKey: "s", CurrentMessage: "hi"},
		)[0].Content,
	} {
		if strings.Contains(content, secret) {
			t.Fatalf("%s contains content read through an escaping symlink:\n%s", name, content)
		}
	}
}

func TestWorkspaceContextFilesFallBackFromEscapingSymlink(t *testing.T) {
	workspace := t.TempDir()
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("SECRET-OUTSIDE-WORKSPACE"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(workspace, "AGENTS.md"),
		[]byte("# Legacy\nWorkspace agent."),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(workspace, "AGENT.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	cb := NewContextBuilder(workspace)
	definition := cb.LoadAgentDefinition()
	if definition.Source != AgentDefinitionSourceAgents || definition.Agent == nil {
		t.Fatalf("expected legacy AGENTS.md fallback, got %+v", definition)
	}
	if strings.Contains(definition.Agent.Body, "SECRET") {
		t.Fatalf("AGENTS.md fallback leaked symlink target: %q", definition.Agent.Body)
	}
	if paths := bootstrapSourcePaths(workspace); !strings.Contains(strings.Join(paths, "\n"), "AGENTS.md") {
		t.Fatalf("cache invalidation paths missing AGENTS.md fallback: %v", paths)
	}
}

func TestWorkspaceContextFilesAllowSymlinksInsideWorkspace(t *testing.T) {
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, "notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "notes", "user.md"), []byte("Name: Ada"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("notes", "user.md"), filepath.Join(workspace, "USER.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	cb := NewContextBuilder(workspace)
	definition := cb.LoadAgentDefinition()
	if definition.User == nil || !strings.Contains(definition.User.Content, "Name: Ada") {
		t.Fatalf("in-workspace symlink should be readable, got %+v", definition.User)
	}
	if !strings.Contains(cb.memory.Snapshot(), "Name: Ada") {
		t.Fatalf("memory snapshot should include in-workspace USER.md")
	}
}
