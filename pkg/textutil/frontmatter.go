package textutil

import "strings"

var newlineReplacer = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// NormalizeNewlines converts "\r\n" and lone "\r" line endings to "\n".
func NormalizeNewlines(s string) string {
	return newlineReplacer.Replace(s)
}

// SplitFrontmatter splits a leading "---" delimited frontmatter block from the
// markdown body. Line endings are normalized to "\n" and the delimiter lines
// may carry trailing whitespace. Without a closed block it returns the content
// unchanged as the body and found is false.
func SplitFrontmatter(content string) (frontmatter, body string, found bool) {
	lines := strings.Split(NormalizeNewlines(content), "\n")
	if strings.TrimRight(lines[0], " \t") != "---" {
		return "", content, false
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], " \t") == "---" {
			body = strings.TrimLeft(strings.Join(lines[i+1:], "\n"), "\n")
			return strings.Join(lines[1:i], "\n"), body, true
		}
	}
	return "", content, false
}
