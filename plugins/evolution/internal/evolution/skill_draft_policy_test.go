package evolution

import (
	"strings"
	"testing"
)

func TestSkillDraftPromptTextIncludesDoNotCaptureRules(t *testing.T) {
	prompt := skillDraftPromptText()

	for _, want := range []string{
		"Do NOT capture as a skill",
		"Environment-dependent failures",
		"Negative claims about tools or features",
		"transient errors",
		"One-off task narratives",
		"Unresolved failures",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("skill draft prompt missing %q:\n%s", want, prompt)
		}
	}
}
