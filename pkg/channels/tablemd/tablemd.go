// Package tablemd provides shared markdown-table segmentation helpers used by
// webhook channel formatters (Slack, Teams, …).
package tablemd

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	markdownTableRe = regexp.MustCompile(`(?m)^(\|[^\n]+\|)\n(\|[-:\|\s]+\|)\n((?:\|[^\n]+\|\n?)+)`)
	codeBlockRe     = regexp.MustCompile("(?s)```.*?```")
)

// ContentSegment represents either a plain-text block or a markdown table within
// a message, as produced by SplitContentWithTables.
type ContentSegment struct {
	Content string
	IsTable bool
}

// SplitContentWithTables splits content into alternating text and table segments.
// Code blocks are protected from table detection so that a table-like pattern
// inside a fenced code block is not mistaken for a real table.
func SplitContentWithTables(content string) []ContentSegment {
	var segments []ContentSegment

	// Protect code blocks from table detection using indexed placeholders.
	var codeBlocks []string
	blockIdx := 0
	protected := codeBlockRe.ReplaceAllStringFunc(content, func(match string) string {
		codeBlocks = append(codeBlocks, match)
		placeholder := fmt.Sprintf("\x00CODEBLOCK_%d\x00", blockIdx)
		blockIdx++
		return placeholder
	})

	matches := markdownTableRe.FindAllStringSubmatchIndex(protected, -1)
	if len(matches) == 0 {
		return []ContentSegment{{Content: content, IsTable: false}}
	}

	restoreCodeBlocks := func(s string) string {
		result := s
		for i, block := range codeBlocks {
			placeholder := fmt.Sprintf("\x00CODEBLOCK_%d\x00", i)
			result = strings.Replace(result, placeholder, block, 1)
		}
		return result
	}

	lastEnd := 0
	for _, match := range matches {
		if match[0] > lastEnd {
			segments = append(segments, ContentSegment{
				Content: restoreCodeBlocks(protected[lastEnd:match[0]]),
				IsTable: false,
			})
		}
		segments = append(segments, ContentSegment{
			Content: restoreCodeBlocks(protected[match[0]:match[1]]),
			IsTable: true,
		})
		lastEnd = match[1]
	}

	if lastEnd < len(protected) {
		segments = append(segments, ContentSegment{
			Content: restoreCodeBlocks(protected[lastEnd:]),
			IsTable: false,
		})
	}

	return segments
}

// IsSeparatorRow reports whether line is a markdown table separator row
// (e.g. |---|---|, | :---: | :---: |).
func IsSeparatorRow(line string) bool {
	cleaned := strings.ReplaceAll(line, "|", "")
	cleaned = strings.ReplaceAll(cleaned, " ", "")
	cleaned = strings.ReplaceAll(cleaned, "-", "")
	cleaned = strings.ReplaceAll(cleaned, ":", "")
	return cleaned == ""
}

// ParseTableRow extracts cell values from a markdown table row string.
func ParseTableRow(line string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "|")
	line = strings.TrimSuffix(line, "|")
	if line == "" {
		return nil
	}
	parts := strings.Split(line, "|")
	var cells []string
	for _, p := range parts {
		cells = append(cells, strings.TrimSpace(p))
	}
	return cells
}
