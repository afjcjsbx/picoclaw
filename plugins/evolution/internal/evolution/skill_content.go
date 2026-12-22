package evolution

import (
	"fmt"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/afjcjsbx/picoclaw/pkg/textutil"
	"github.com/afjcjsbx/picoclaw/plugins/evolution/internal/skills"
)

const (
	maxMatchedSkillExcerptCount = 5
	maxMatchedSkillExcerptChars = 1400
	maxComponentGuidanceChars   = 520
)

type matchedSkillExcerpt struct {
	Name        string
	Description string
	Body        string
}

func loadMatchedSkillExcerpts(matches []skills.SkillInfo) []matchedSkillExcerpt {
	excerpts := make([]matchedSkillExcerpt, 0, min(len(matches), maxMatchedSkillExcerptCount))
	for _, match := range matches {
		if len(excerpts) >= maxMatchedSkillExcerptCount {
			break
		}
		body := readSkillBodyExcerpt(match.Path)
		if body == "" {
			continue
		}
		excerpts = append(excerpts, matchedSkillExcerpt{
			Name:        strings.TrimSpace(match.Name),
			Description: strings.TrimSpace(match.Description),
			Body:        body,
		})
	}
	return excerpts
}

func readSkillBodyExcerpt(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	body := strings.TrimSpace(stripSkillFrontmatter(string(data)))
	if body == "" {
		return ""
	}
	body = strings.Join(strings.Fields(body), " ")
	if len(body) <= maxMatchedSkillExcerptChars {
		return body
	}
	truncated := strings.TrimSpace(textutil.TruncateBytes(body, maxMatchedSkillExcerptChars))
	if truncated == "" {
		return ""
	}
	return trimAtReadableBoundary(body, utf8.RuneCountInString(truncated))
}

func summarizeMatchedSkillExcerpts(matches []skills.SkillInfo) string {
	excerpts := loadMatchedSkillExcerpts(matches)
	if len(excerpts) == 0 {
		return "none"
	}

	parts := make([]string, 0, len(excerpts))
	for _, excerpt := range excerpts {
		header := excerpt.Name
		if excerpt.Description != "" {
			header += ": " + excerpt.Description
		}
		parts = append(parts, fmt.Sprintf("### %s\n%s", header, excerpt.Body))
	}
	return strings.Join(parts, "\n\n")
}

func synthesizedComponentBreakdown(matches []skills.SkillInfo) string {
	excerpts := loadMatchedSkillExcerpts(matches)
	if len(excerpts) == 0 {
		return "- No component skill content was available when this shortcut was generated."
	}

	lines := make([]string, 0, len(excerpts))
	for _, excerpt := range excerpts {
		guidance := conciseComponentGuidance(excerpt)
		if guidance == "" {
			continue
		}
		lines = append(lines, fmt.Sprintf("- `%s`: %s", excerpt.Name, guidance))
	}
	if len(lines) == 0 {
		return "- Component skill content was available, but no concise guidance could be extracted."
	}
	return strings.Join(lines, "\n")
}

func conciseComponentGuidance(excerpt matchedSkillExcerpt) string {
	description := strings.TrimSpace(excerpt.Description)
	body := trimComponentGuidance(excerpt.Body)
	switch {
	case description != "" && body != "":
		return trimComponentGuidance(description + " " + body)
	case description != "":
		return trimComponentGuidance(description)
	default:
		return body
	}
}

func trimComponentGuidance(content string) string {
	content = strings.TrimSpace(content)
	if content == "" {
		return ""
	}
	content = strings.NewReplacer(
		"#### ", "",
		"### ", "",
		"## ", "",
		"# ", "",
		"**", "",
	).Replace(content)
	content = strings.TrimSpace(content)
	return trimAtReadableBoundary(content, maxComponentGuidanceChars)
}

func collapseWhitespace(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// deployableSummary turns a stored task summary into a complete single-line
// sentence that is safe to embed in a skill document. Stored summaries may be
// truncated with a trailing ellipsis; keep only a complete sentence prefix.
func deployableSummary(summary string) string {
	excerpt := completeSentenceExcerpt(summary, taskRecordSummaryMaxRunes)
	if excerpt == "" {
		return ""
	}
	return collapseWhitespace(excerpt)
}

// completeSentenceExcerpt returns text or a prefix that ends at a complete
// sentence or paragraph boundary. It never returns a partial sentence or adds
// an ellipsis, so generated skill bodies do not contain cut-off prose.
func completeSentenceExcerpt(text string, maxRunes int) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}
	truncated := strings.HasSuffix(text, "...")
	if truncated {
		text = strings.TrimSpace(strings.TrimSuffix(text, "..."))
		if text == "" {
			return ""
		}
	}
	full := []rune(text)
	if maxRunes <= 0 || len(full) <= maxRunes {
		if truncated {
			// The source itself was cut off; retain only a complete boundary.
			return completePrefixAtBoundary(full, len(full))
		}
		return text
	}
	limit := maxRunes
	if limit > len(full) {
		limit = len(full)
	}
	return completePrefixAtBoundary(full, limit)
}

func completePrefixAtBoundary(runes []rune, limit int) string {
	cut := lastCompleteBoundaryCut(runes, limit)
	if cut <= 0 {
		return ""
	}
	return strings.TrimSpace(string(runes[:cut]))
}

func lastCompleteBoundaryCut(runes []rune, limit int) int {
	if limit <= 0 {
		return -1
	}
	if limit > len(runes) {
		limit = len(runes)
	}
	cut := -1
	for i := 0; i < limit; i++ {
		switch runes[i] {
		case '\n':
			if isParagraphBreak(runes, i) {
				cut = i
			}
		case '.', '!', '?':
			if i+1 >= len(runes) || unicode.IsSpace(runes[i+1]) {
				cut = i + 1
			}
		case '。', '！', '？':
			cut = i + 1
		}
	}
	return cut
}

func isParagraphBreak(runes []rune, index int) bool {
	if index < 0 || index >= len(runes) || runes[index] != '\n' {
		return false
	}
	if strings.TrimSpace(string(runes[:index])) == "" {
		return false
	}
	next := index + 1
	for next < len(runes) && (runes[next] == ' ' || runes[next] == '\t' || runes[next] == '\r') {
		next++
	}
	return next < len(runes) && runes[next] == '\n'
}

func stripLeadingMarkdownHeadings(text string) string {
	lines := strings.Split(text, "\n")
	for len(lines) > 0 {
		trimmed := strings.TrimSpace(lines[0])
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			break
		}
		lines = lines[1:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}
