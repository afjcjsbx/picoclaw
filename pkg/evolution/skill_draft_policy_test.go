package evolution

import (
	"strings"
	"testing"
)

func TestSkillDraftPromptTextIncludesLessonLayer(t *testing.T) {
	prompt := skillDraftPromptText()

	for _, want := range []string{
		"class-level umbrella skill",
		"Procedure first",
		"A pitfall must be a generalizable imperative rule plus one clause explaining WHY",
		"No PR or issue numbers, ticket IDs, dates, commit hashes, or quoted user text",
		"The same lesson learned twice is ONE rule",
		"Do not restate what the environment already teaches",
		"Fix a wrong skill in place",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("skill draft prompt missing %q:\n%s", want, prompt)
		}
	}
}
