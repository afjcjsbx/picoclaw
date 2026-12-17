package evolution

import (
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/textutil"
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

func TestNormalizeDeployableDescriptionFlattensMultilineYAML(t *testing.T) {
	testCases := []struct {
		name string
		body string
	}{
		{
			name: "block scalar",
			body: "---\nname: weather\ndescription: |-\n  Use this skill to check weather.\n  Prefer city names.\n---\n# Weather\nUse city names.\n",
		},
		{
			name: "continuation lines",
			body: "---\nname: weather\ndescription: Use this skill to check weather.\n  Prefer city names.\n---\n# Weather\nUse city names.\n",
		},
	}
	const want = "---\nname: weather\ndescription: Use this skill to check weather. Prefer city names.\n---\n# Weather\nUse city names.\n"
	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			got := normalizeDeployableDescription(tt.body)
			if got != want {
				t.Fatalf("normalizeDeployableDescription = %q, want %q", got, want)
			}
			frontmatter, _, _ := textutil.SplitFrontmatter(got)
			fields, err := parseSkillFrontmatterFields(frontmatter, false)
			if err != nil {
				t.Fatalf("parseSkillFrontmatterFields: %v", err)
			}
			if fields["description"] != "Use this skill to check weather. Prefer city names." {
				t.Fatalf("description = %q", fields["description"])
			}
		})
	}
}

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
