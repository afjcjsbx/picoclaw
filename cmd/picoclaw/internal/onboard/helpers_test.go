package onboard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	picoclaw "github.com/sipeed/picoclaw"
)

func TestEmbeddedAgentSkillUsesEvolutionPlugin(t *testing.T) {
	data, err := picoclaw.OnboardWorkspace.ReadFile("workspace/skills/picoclaw-agent/SKILL.md")
	if err != nil {
		t.Fatalf("read embedded agent skill: %v", err)
	}
	skill := string(data)
	if strings.Contains(skill, "The `evolution` block controls self-evolution") ||
		strings.Contains(skill, "state_dir") {
		t.Fatal("embedded agent skill still documents the removed core evolution config")
	}
	if !strings.Contains(skill, "plugins/evolution") {
		t.Fatal("embedded agent skill does not point at the evolution plugin")
	}
}

func TestCopyEmbeddedToTargetUsesStructuredAgentFiles(t *testing.T) {
	targetDir := t.TempDir()

	if err := copyEmbeddedToTarget(targetDir); err != nil {
		t.Fatalf("copyEmbeddedToTarget() error = %v", err)
	}

	agentPath := filepath.Join(targetDir, "AGENT.md")
	if _, err := os.Stat(agentPath); err != nil {
		t.Fatalf("expected %s to exist: %v", agentPath, err)
	}

	soulPath := filepath.Join(targetDir, "SOUL.md")
	if _, err := os.Stat(soulPath); err != nil {
		t.Fatalf("expected %s to exist: %v", soulPath, err)
	}

	userPath := filepath.Join(targetDir, "USER.md")
	if _, err := os.Stat(userPath); err != nil {
		t.Fatalf("expected %s to exist: %v", userPath, err)
	}

	for _, legacyName := range []string{"AGENTS.md", "IDENTITY.md"} {
		legacyPath := filepath.Join(targetDir, legacyName)
		if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
			t.Fatalf("expected legacy file %s to be absent, got err=%v", legacyPath, err)
		}
	}
}
