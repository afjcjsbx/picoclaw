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
	if !strings.HasSuffix(got, "...") {
		t.Fatalf("excerpt = %q, want truncation marker", got)
	}
}
