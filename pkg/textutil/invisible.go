package textutil

import "strings"

// IsInvisibleRune reports whether r is a format or filler character that can
// carry hidden text or alter prompt delimiters without a visible glyph.
// Zero-width joiners/non-joiners (U+200C/U+200D) and variation selectors are
// deliberately excluded because emoji sequences and several scripts need them.
func IsInvisibleRune(r rune) bool {
	switch {
	case r >= 0xE0000 && r <= 0xE007F, // Unicode TAG block
		r >= 0x202A && r <= 0x202E,   // bidi embedding/override
		r >= 0x2066 && r <= 0x2069,   // bidi isolates
		r == 0x200B,                  // zero width space
		r == 0x200E || r == 0x200F,   // LRM / RLM
		r == 0x2060,                  // word joiner
		r >= 0x2061 && r <= 0x2064,   // invisible math operators
		r >= 0x206A && r <= 0x206F,   // deprecated format controls
		r == 0xFEFF,                  // BOM / zero width no-break space
		r == 0x00AD,                  // soft hyphen
		r == 0x034F,                  // combining grapheme joiner
		r == 0x061C,                  // Arabic letter mark
		r == 0x115F || r == 0x1160,   // Hangul fillers
		r == 0x17B4 || r == 0x17B5,   // Khmer inherent vowels
		r == 0x180E,                  // Mongolian vowel separator
		r == 0x3164 || r == 0xFFA0,   // Hangul fillers
		r >= 0xFFF9 && r <= 0xFFFB,   // interlinear annotation controls
		r >= 0x1BCA0 && r <= 0x1BCA3, // shorthand format controls
		r >= 0x1D173 && r <= 0x1D17A: // musical format controls
		return true
	}
	return false
}

// HasInvisibleUnicode reports whether s contains an invisible format rune.
func HasInvisibleUnicode(s string) bool {
	return strings.IndexFunc(s, IsInvisibleRune) >= 0
}

// StripInvisibleUnicode removes invisible format runes from s. It returns s
// unchanged without allocating when nothing needs removal.
func StripInvisibleUnicode(s string) string {
	if !HasInvisibleUnicode(s) {
		return s
	}
	return stripInvisibleRunes(s, IsInvisibleRune)
}

func stripInvisibleRunes(s string, drop func(rune) bool) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if !drop(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
