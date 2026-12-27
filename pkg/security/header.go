package security

import (
	"strings"
	"unicode"

	"github.com/afjcjsbx/picoclaw/pkg/textutil"
)

// DefaultHeaderMaxRunes bounds a sanitized metadata value such as a sender
// name, task name, channel or chat identifier before it enters a prompt.
const DefaultHeaderMaxRunes = 200

// SanitizeHeaderValue makes an arbitrary metadata value safe for a single-line
// prompt header: invisible format runes and model tokens/markers are removed,
// control and line-break characters become spaces, whitespace is collapsed,
// and the result is truncated to maxRunes (or DefaultHeaderMaxRunes when
// maxRunes is non-positive).
func SanitizeHeaderValue(value string, maxRunes int) string {
	if value == "" {
		return ""
	}
	if maxRunes <= 0 {
		maxRunes = DefaultHeaderMaxRunes
	}
	var out strings.Builder
	out.Grow(min(len(value), maxRunes*4))
	written := 0
	pendingSpace := false
	wroteAny := false
	for _, r := range value {
		if textutil.IsInvisibleRune(r) {
			continue
		}
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if wroteAny {
				pendingSpace = true
			}
			continue
		}
		if pendingSpace {
			if written >= maxRunes {
				break
			}
			out.WriteByte(' ')
			written++
			pendingSpace = false
		}
		if written >= maxRunes {
			break
		}
		out.WriteRune(r)
		written++
		wroteAny = true
	}
	sanitized := sanitizeExternalContentText(out.String())
	return textutil.TruncateRunesWithSuffix(sanitized, maxRunes, "")
}
