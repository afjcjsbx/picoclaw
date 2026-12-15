package evolution

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTrimAtReadableBoundaryKeepsCompleteSentenceWithoutEllipsis(t *testing.T) {
	content := "First sentence is complete. Second sentence should be omitted because it is long."
	got := trimAtReadableBoundary(content, 40)
	if got != "First sentence is complete." {
		t.Fatalf("trimAtReadableBoundary = %q", got)
	}
	if strings.HasSuffix(got, "...") {
		t.Fatalf("trimAtReadableBoundary must not append ellipsis: %q", got)
	}
}

func TestCompleteSentenceExcerptAvoidsPartialMarkdownLink(t *testing.T) {
	text := "## Heading\n\nA complete sentence ends here.\n- Next [link](https://example.com/partial..."
	got := completeSentenceExcerpt(text, 120)
	if got != "## Heading\n\nA complete sentence ends here." {
		t.Fatalf("completeSentenceExcerpt = %q", got)
	}
}

func TestYAMLScalarQuotesReservedAndIndicatorValues(t *testing.T) {
	values := []string{
		"null",
		"Null",
		"~",
		"true",
		"false",
		": leading colon",
		", leading comma",
		"- leading dash",
		"# leading comment",
		"Use this skill when the task matches the workflow.",
		"line: break",
		`contains "double" quotes`,
		"contains 'single' quotes",
		"suffix # comment",
	}
	for _, value := range values {
		frontmatter := "description: " + yamlScalar(value)
		fields, err := parseSkillFrontmatterFields(frontmatter, false)
		if err != nil {
			t.Fatalf("parseSkillFrontmatterFields(%q): %v", value, err)
		}
		if fields["description"] != value {
			t.Fatalf(
				"description round-trip = %q, want %q (scalar %q)",
				fields["description"],
				value,
				yamlScalar(value),
			)
		}
	}
}

func TestTrimAtReadableBoundaryRestoresFallbackBoundariesWithoutEllipsis(t *testing.T) {
	testCases := []struct {
		name    string
		content string
		maxLen  int
		want    string
	}{
		{
			name:    "whitespace fallback",
			content: "alpha beta gamma delta epsilon",
			maxLen:  20,
			want:    "alpha beta gamma",
		},
		{
			name:    "colon fallback",
			content: "Parte prima: parte seconda molto lunga",
			maxLen:  15,
			want:    "Parte prima",
		},
		{
			name:    "CJK comma fallback",
			content: "第一阶段，第二阶段内容很长",
			maxLen:  8,
			want:    "第一阶段",
		},
		{
			name:    "no separator fallback",
			content: "abcdefghij",
			maxLen:  5,
			want:    "abcde",
		},
	}
	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			got := trimAtReadableBoundary(tt.content, tt.maxLen)
			if got != tt.want {
				t.Fatalf("trimAtReadableBoundary = %q, want %q", got, tt.want)
			}
			if strings.HasSuffix(got, "...") {
				t.Fatalf("trimAtReadableBoundary appended ellipsis: %q", got)
			}
		})
	}
}

func TestCompleteSentenceExcerptDoesNotCutAtSingleNewline(t *testing.T) {
	got := completeSentenceExcerpt("The price is\n$12 and...", 120)
	if got != "" {
		t.Fatalf("completeSentenceExcerpt = %q, want empty for soft-wrapped partial sentence", got)
	}
}

func TestCompleteSentenceExcerptCutsAtParagraphBreak(t *testing.T) {
	got := completeSentenceExcerpt("First paragraph\n\nSecond paragraph without end...", 120)
	if got != "First paragraph" {
		t.Fatalf("completeSentenceExcerpt = %q, want %q", got, "First paragraph")
	}
}

func TestCompleteSentenceExcerptRecognizesCJKBoundariesWithoutSpaces(t *testing.T) {
	got := completeSentenceExcerpt("整理新闻。后续内容被截断...", 120)
	if got != "整理新闻。" {
		t.Fatalf("completeSentenceExcerpt = %q, want %q", got, "整理新闻。")
	}
}

func TestTrimAtReadableBoundaryRecognizesCJKBoundariesWithoutSpaces(t *testing.T) {
	content := "整理新闻。后续内容被截断"
	got := trimAtReadableBoundary(content, 8)
	if got != "整理新闻。" {
		t.Fatalf("trimAtReadableBoundary = %q, want %q", got, "整理新闻。")
	}
}

func TestReadSkillBodyExcerptPreservesUTF8(t *testing.T) {
	path := filepath.Join(t.TempDir(), "SKILL.md")
	body := strings.Repeat("中文完整句子。", 400)
	if err := os.WriteFile(path, []byte("---\nname: sample\ndescription: sample\n---\n"+body), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	got := readSkillBodyExcerpt(path)
	if !utf8.ValidString(got) {
		t.Fatalf("excerpt is not valid UTF-8: %q", got)
	}
	if strings.ContainsRune(got, '\uFFFD') {
		t.Fatalf("excerpt contains replacement rune: %q", got)
	}
	if strings.Contains(got, "...") {
		t.Fatalf("excerpt must not append ellipsis: %q", got)
	}
	if !strings.HasSuffix(got, "。") {
		t.Fatalf("excerpt = %q, want complete sentence ending", got)
	}
	if len(got) > maxMatchedSkillExcerptChars {
		t.Fatalf("excerpt length = %d, want <= %d", len(got), maxMatchedSkillExcerptChars)
	}
}
