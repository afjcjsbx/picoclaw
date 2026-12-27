package textutil

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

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

func isInvisibleRuneForDetection(r rune) bool {
	return IsInvisibleRune(r) || r == 0x200C || r == 0x200D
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

// StripInvisibleUnicodeForDetection removes invisible runes including
// zero-width joiners so obfuscated keywords compare as contiguous text.
func StripInvisibleUnicodeForDetection(s string) string {
	if strings.IndexFunc(s, isInvisibleRuneForDetection) < 0 {
		return s
	}
	return stripInvisibleRunes(s, isInvisibleRuneForDetection)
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

var securityHomoglyphs = map[rune]rune{
	// Common leetspeak substitutions.
	'0': 'o', '1': 'i', '3': 'e', '4': 'a', '5': 's', '7': 't', '8': 'b', '@': 'a',
	// Cyrillic lookalikes.
	'а': 'a', 'в': 'b', 'с': 'c', 'е': 'e', 'н': 'h', 'к': 'k', 'м': 'm',
	'о': 'o', 'р': 'p', 'т': 't', 'х': 'x', 'у': 'y', 'і': 'i', 'ј': 'j',
	'ѕ': 's', 'ԁ': 'd', 'ԛ': 'q', 'ԝ': 'w', 'һ': 'h', 'ӏ': 'l',
	// Greek lookalikes.
	'α': 'a', 'β': 'b', 'ε': 'e', 'ζ': 'z', 'η': 'h', 'ι': 'i', 'κ': 'k',
	'μ': 'm', 'ν': 'n', 'ο': 'o', 'ρ': 'p', 'τ': 't', 'υ': 'u', 'χ': 'x',
	'ω': 'w', 'ϲ': 'c', 'ϳ': 'j', 'ϱ': 'p',
}

// FoldSecurityText normalizes text for advisory suspicious-pattern matching:
// invisible characters are removed, compatibility forms are NFKD-decomposed,
// combining marks are dropped, and common confusables are mapped to ASCII.
// The result is only used for detection, never shown to the model.
func FoldSecurityText(s string) string {
	if s == "" {
		return s
	}
	needsFold := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= utf8.RuneSelf {
			needsFold = true
			break
		}
		switch c {
		case '0', '1', '3', '4', '5', '7', '8', '@':
			needsFold = true
		}
		if needsFold {
			break
		}
	}
	if !needsFold {
		return s
	}
	stripped := StripInvisibleUnicodeForDetection(s)
	decomposed := norm.NFKD.String(stripped)
	var b strings.Builder
	b.Grow(len(decomposed))
	for _, r := range decomposed {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		lower := unicode.ToLower(r)
		if mapped, ok := securityHomoglyphs[lower]; ok {
			b.WriteRune(mapped)
			continue
		}
		b.WriteRune(lower)
	}
	return b.String()
}
