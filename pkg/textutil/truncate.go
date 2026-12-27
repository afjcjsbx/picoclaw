// Package textutil holds small, dependency-free text helpers shared across the
// codebase.
package textutil

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// ellipsis is the suffix appended when a truncation shortens a string.
const ellipsis = "..."

// headTailHeadRatio is the share of the truncation budget kept from the start
// of oversized text; the rest is kept from the end. Errors surface early while
// the most recent lines matter most, so the tail gets the larger share.
const headTailHeadRatio = 0.4

// TruncateRunes keeps at most maxRunes runes and appends "..." when shortened.
// The suffix is not counted toward maxRunes. A non-positive maxRunes returns
// "..." for non-empty input, matching the historical behavior of this helper.
func TruncateRunes(s string, maxRunes int) string {
	return TruncateRunesWithSuffix(s, maxRunes, ellipsis)
}

// TruncateRunesWithSuffix is TruncateRunes with a caller-chosen suffix. The
// suffix is not counted toward maxRunes.
func TruncateRunesWithSuffix(s string, maxRunes int, suffix string) string {
	if maxRunes <= 0 {
		if s == "" {
			return s
		}
		return suffix
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i] + suffix
		}
		n++
	}
	return s
}

// TruncateRunesTotal keeps the result within maxRunes runes, including the
// "..." suffix when one is added. This is the semantic used by user-facing
// previews: a caller that budgets N characters gets at most N.
func TruncateRunesTotal(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}

	keep, suffix := maxRunes, ""
	if maxRunes > len(ellipsis) {
		keep, suffix = maxRunes-len(ellipsis), ellipsis
	}

	count := 0
	cut := len(s)
	for i := range s {
		if count == keep {
			cut = i
		}
		if count == maxRunes {
			return s[:cut] + suffix
		}
		count++
	}
	return s
}

// TruncateBytes cuts s to at most maxBytes bytes without splitting a UTF-8
// rune. It adds no suffix; callers that want one append it themselves.
func TruncateBytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	return trimPartialUTF8Suffix(s[:maxBytes])
}

// TrimPartialUTF8Suffix removes trailing bytes that form an incomplete UTF-8
// sequence. It leaves a deliberately encoded U+FFFD (three bytes) intact.
func TrimPartialUTF8Suffix(data []byte) []byte {
	for len(data) > 0 {
		r, size := utf8.DecodeLastRune(data)
		if r != utf8.RuneError || size > 1 {
			return data
		}
		data = data[:len(data)-1]
	}
	return data
}

// TrimPartialUTF8Prefix removes leading bytes that form an incomplete UTF-8
// sequence. It leaves a deliberately encoded U+FFFD (three bytes) intact.
func TrimPartialUTF8Prefix(data []byte) []byte {
	for len(data) > 0 {
		r, size := utf8.DecodeRune(data)
		if r != utf8.RuneError || size > 1 {
			return data
		}
		data = data[1:]
	}
	return data
}

// TruncateHeadTail keeps the first 40% and the last 60% of maxRunes around
// marker. It returns the text unchanged, with false, when it already fits or
// when maxRunes is not positive. Both cuts are rune-safe.
func TruncateHeadTail(s string, maxRunes int, marker string) (string, bool) {
	truncated, _, _, ok := truncateHeadTailWithBounds(s, maxRunes, marker)
	return truncated, ok
}

// truncateHeadTailWithBounds is TruncateHeadTail that also reports the byte
// offsets of the kept head and tail in s. It counts and walks the text once,
// so a caller that needs both the bounded text and where the preview cut does
// not scan a large page twice.
func truncateHeadTailWithBounds(s string, maxRunes int, marker string) (string, int, int, bool) {
	total := utf8.RuneCountInString(s)
	if maxRunes <= 0 || total <= maxRunes {
		return s, 0, 0, false
	}

	headBudget, tailBudget := HeadTailBudgets(maxRunes)
	headEnd, tailStart := HeadTailOffsets(s, headBudget, tailBudget)
	return s[:headEnd] + marker + s[tailStart:], headEnd, tailStart, true
}

// TruncateHeadTailLabel is TruncateHeadTail using the shared
// "<LABEL> TRUNCATED - N chars omitted out of T total" notice as the marker.
func TruncateHeadTailLabel(s string, maxRunes int, label string) (string, bool) {
	truncated, _, _, ok := TruncateHeadTailLabelWithBounds(s, maxRunes, label)
	return truncated, ok
}

// TruncateHeadTailLabelWithBounds is TruncateHeadTailLabel that also reports
// the byte offsets of the kept head and tail in s.
func TruncateHeadTailLabelWithBounds(s string, maxRunes int, label string) (string, int, int, bool) {
	total := utf8.RuneCountInString(s)
	if maxRunes <= 0 || total <= maxRunes {
		return s, 0, 0, false
	}

	headBudget, tailBudget := HeadTailBudgets(maxRunes)
	headEnd, tailStart := HeadTailOffsets(s, headBudget, tailBudget)
	notice := HeadTailNotice(label, total-headBudget-tailBudget, total)
	return s[:headEnd] + notice + s[tailStart:], headEnd, tailStart, true
}

// HeadTailNotice renders the standard middle marker for a head+tail cut.
func HeadTailNotice(label string, omitted, total int) string {
	return fmt.Sprintf(
		"\n\n... [%s TRUNCATED - %s chars omitted out of %s total] ...\n\n",
		label, formatCount(omitted), formatCount(total),
	)
}

// HeadTailBudgets splits maxRunes into the head and tail shares kept by a
// head+tail truncation.
func HeadTailBudgets(maxRunes int) (head, tail int) {
	head = int(float64(maxRunes) * headTailHeadRatio)
	return head, maxRunes - head
}

// HeadTailOffsets returns the byte offsets of the first headRunes and the last
// tailRunes of text. Both cuts are rune-safe.
func HeadTailOffsets(text string, headRunes, tailRunes int) (headEnd, tailStart int) {
	return runePrefixBytes(text, headRunes), runeSuffixStart(text, tailRunes)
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

// trimPartialUTF8Suffix is TrimPartialUTF8Suffix for a string slice that ends
// on a byte rather than a rune boundary.
func trimPartialUTF8Suffix(s string) string {
	end := len(s)
	for end > 0 {
		r, size := utf8.DecodeLastRuneInString(s[:end])
		if r != utf8.RuneError || size > 1 {
			break
		}
		end--
	}
	return s[:end]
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
