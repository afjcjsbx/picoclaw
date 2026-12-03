package toolshared

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// HeadTailHeadRatio is the share of the truncation budget kept from the start
// of oversized tool output; the rest is kept from the end. Errors surface early
// while the most recent lines matter most, so the tail gets the larger share.
const HeadTailHeadRatio = 0.4

// TruncateHeadTail bounds text to maxRunes when it is longer: the first 40% and
// the last 60% of the budget are kept around a single omission notice, so the
// kept text is exactly maxRunes long and the notice rides on top. It returns
// the text unchanged, with false, when it already fits or when maxRunes is not
// positive. Both cuts are rune-safe.
//
// The notice wording is the shared "<LABEL> TRUNCATED - N chars omitted out of
// T total" shape, so downstream code that recognizes the marker sees one form
// regardless of which tool produced the output.
func TruncateHeadTail(text string, maxRunes int, label string) (string, bool) {
	truncated, _, _, ok := TruncateHeadTailWithBounds(text, maxRunes, label)
	return truncated, ok
}

// TruncateHeadTailWithBounds is TruncateHeadTail that also reports the byte
// offsets of the kept head and tail in text. It counts and walks the text once,
// so a caller that needs both the bounded text and where the preview cut does
// not scan a large page twice.
func TruncateHeadTailWithBounds(
	text string,
	maxRunes int,
	label string,
) (truncated string, headEnd, tailStart int, ok bool) {
	total := utf8.RuneCountInString(text)
	if maxRunes <= 0 || total <= maxRunes {
		return text, 0, 0, false
	}

	headBudget, tailBudget := HeadTailBudgets(maxRunes)
	notice := fmt.Sprintf(
		"\n\n... [%s TRUNCATED - %s chars omitted out of %s total] ...\n\n",
		label, formatCount(total-headBudget-tailBudget), formatCount(total),
	)
	headEnd, tailStart = HeadTailOffsets(text, headBudget, tailBudget)
	return text[:headEnd] + notice + text[tailStart:], headEnd, tailStart, true
}

// HeadTailBudgets splits maxRunes into the head and tail shares kept by a
// head+tail truncation.
func HeadTailBudgets(maxRunes int) (head, tail int) {
	head = int(float64(maxRunes) * HeadTailHeadRatio)
	return head, maxRunes - head
}

// HeadTailOffsets returns the byte offsets of the first headRunes and the last
// tailRunes of text. Both cuts are rune-safe.
func HeadTailOffsets(text string, headRunes, tailRunes int) (headEnd, tailStart int) {
	return runePrefixBytes(text, headRunes), runeSuffixStart(text, tailRunes)
}

// HeadTailBounds returns the byte offsets TruncateHeadTail keeps from text: the
// head is text[:headEnd] and the tail is text[tailStart:]. The omitted middle
// is text[headEnd:tailStart]. ok is false when text fits maxRunes and is not
// truncated.
func HeadTailBounds(text string, maxRunes int) (headEnd, tailStart int, ok bool) {
	if maxRunes <= 0 || utf8.RuneCountInString(text) <= maxRunes {
		return 0, 0, false
	}
	headBudget, tailBudget := HeadTailBudgets(maxRunes)
	headEnd, tailStart = HeadTailOffsets(text, headBudget, tailBudget)
	return headEnd, tailStart, true
}

// RunePrefix returns the first n runes of s, cut on a rune boundary.
func RunePrefix(s string, n int) string {
	return s[:runePrefixBytes(s, n)]
}

// RuneSuffix returns the last n runes of s, cut on a rune boundary.
func RuneSuffix(s string, n int) string {
	return s[runeSuffixStart(s, n):]
}

// runePrefixBytes returns the byte length of the first n runes of s. It lets
// callers slice the source string without materializing a prefix copy.
func runePrefixBytes(s string, n int) int {
	if n <= 0 {
		return 0
	}
	end := 0
	for i := 0; i < n && end < len(s); i++ {
		_, width := utf8.DecodeRuneInString(s[end:])
		end += width
	}
	return end
}

// runeSuffixStart returns the byte offset where the last n runes of s begin.
func runeSuffixStart(s string, n int) int {
	if n <= 0 {
		return len(s)
	}
	start := len(s)
	for i := 0; i < n && start > 0; i++ {
		_, width := utf8.DecodeLastRuneInString(s[:start])
		start -= width
	}
	return start
}

// formatCount renders a non-negative count with thousands separators, matching
// the notice format used across truncation messages (e.g. "48,166").
func formatCount(n int) string {
	digits := fmt.Sprintf("%d", n)
	negative := strings.HasPrefix(digits, "-")
	if negative {
		digits = digits[1:]
	}

	var out strings.Builder
	if negative {
		out.WriteByte('-')
	}
	for i, digit := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			out.WriteByte(',')
		}
		out.WriteRune(digit)
	}
	return out.String()
}
