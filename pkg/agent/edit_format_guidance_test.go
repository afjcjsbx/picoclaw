package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModelEditFormatGuidanceForGLMPrefersReplaceEdit(t *testing.T) {
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "go.mod"), []byte("module example.com/demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PICOCLAW_BUILTIN_SKILLS", t.TempDir())
	cb := NewContextBuilder(workspace)

	system := cb.BuildMessagesFromPrompt(PromptBuildRequest{
		CurrentMessage: "fix the bug",
		Model:          "opencode-go/glm-5.3-flash",
	})[0].Content
	for _, want := range []string{"## File editing", "`edit_file`", "`old_text`/`new_text`", "Do not use shell `sed`"} {
		if !strings.Contains(system, want) {
			t.Fatalf("GLM prompt missing %q:\n%s", want, system)
		}
	}
}

func TestModelEditFormatGuidanceForGPTUsesV4APatch(t *testing.T) {
	system := NewContextBuilder(t.TempDir()).BuildMessagesFromPrompt(PromptBuildRequest{
		CurrentMessage: "fix the bug",
		Model:          "openai/gpt-6",
	})[0].Content
	if !strings.Contains(system, "V4A `patch` argument") {
		t.Fatalf("GPT prompt missing V4A patch guidance:\n%s", system)
	}
	if strings.Contains(system, "`old_text`/`new_text`") {
		t.Fatalf("GPT prompt got replace-family guidance:\n%s", system)
	}
}

func TestModelEditFormatGuidanceSkippedForUnknownModel(t *testing.T) {
	system := NewContextBuilder(t.TempDir()).BuildMessagesFromPrompt(PromptBuildRequest{
		CurrentMessage: "fix the bug",
		Model:          "unknown-local-model",
	})[0].Content
	if strings.Contains(system, "## File editing") {
		t.Fatalf("unknown model received edit-format guidance:\n%s", system)
	}
}

func TestModelEditFormatGuidanceRespectsMissingTools(t *testing.T) {
	system := NewContextBuilder(t.TempDir()).BuildMessagesFromPrompt(PromptBuildRequest{
		CurrentMessage: "fix the bug",
		Model:          "glm-5.3-flash",
		AllowedTools:   []string{"read_file"},
	})[0].Content
	if strings.Contains(system, "## File editing") {
		t.Fatalf("restricted profile received edit-format guidance naming unavailable tools:\n%s", system)
	}
}

func TestEditFormatFamilyMatchesModelVariants(t *testing.T) {
	cases := map[string]string{
		"glm-5.3-flash":                   "replace",
		"opencode-go/glm-5.3-flash":       "replace",
		"anthropic/claude-sonnet-4.6":     "replace",
		"openrouter/deepseek/deepseek-v4": "replace",
		"openai/gpt-6.2":                  "v4a",
		"codex-mini":                      "v4a",
		"some-random-model":               "",
		"":                                "",
	}
	for model, want := range cases {
		if got := editFormatFamily(model); got != want {
			t.Errorf("editFormatFamily(%q) = %q, want %q", model, got, want)
		}
	}
}
