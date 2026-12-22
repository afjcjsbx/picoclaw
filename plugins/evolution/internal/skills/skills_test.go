package skills

import (
	"os"
	"path/filepath"
	"testing"
)

func writeSkill(t *testing.T, root, name, content string) {
	t.Helper()
	dir := filepath.Join(root, "skills", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

func TestListSkillsParsesYAMLFrontmatter(t *testing.T) {
	workspace := t.TempDir()
	writeSkill(t, workspace, "weather", `---
name: weather
description: >-
  Look up the weather
  for a city.
---
# Weather
`)
	loader := NewSkillsLoader(workspace, "", "")
	skills := loader.ListSkills()
	if len(skills) != 1 {
		t.Fatalf("skills = %+v, want one", skills)
	}
	if skills[0].Name != "weather" {
		t.Fatalf("name = %q", skills[0].Name)
	}
	if skills[0].Description != "Look up the weather for a city." {
		t.Fatalf("description = %q", skills[0].Description)
	}
}

func TestListSkillsQuotedFrontmatter(t *testing.T) {
	workspace := t.TempDir()
	writeSkill(t, workspace, "weather", `---
name: "weather"
description: "Say hello"
---
body
`)
	skills := NewSkillsLoader(workspace, "", "").ListSkills()
	if len(skills) != 1 || skills[0].Description != "Say hello" {
		t.Fatalf("skills = %+v", skills)
	}
}

func TestListSkillsInvalidFrontmatterFallsBackToDirectory(t *testing.T) {
	workspace := t.TempDir()
	writeSkill(t, workspace, "weather", `---
name: [not-a-string
---
body
`)
	skills := NewSkillsLoader(workspace, "", "").ListSkills()
	if len(skills) != 1 {
		t.Fatalf("skills = %+v, want one", skills)
	}
	if skills[0].Name != "weather" || skills[0].Description != "" {
		t.Fatalf("skill = %+v, want directory name and empty description", skills[0])
	}
}

func TestValidateSkillName(t *testing.T) {
	for _, name := range []string{"weather", "weather-2", "a"} {
		if err := ValidateSkillName(name); err != nil {
			t.Fatalf("ValidateSkillName(%q): %v", name, err)
		}
	}
	for _, name := range []string{"", "../escape", "a/b", `a\b`, ".hidden", "-leading", "trailing-", "has space", "emoji-☀"} {
		if err := ValidateSkillName(name); err == nil {
			t.Fatalf("ValidateSkillName(%q) accepted an invalid name", name)
		}
	}
}
