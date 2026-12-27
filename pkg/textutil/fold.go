package textutil

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Normalize returns s in NFC. Callers that compare user text should normalize
// both sides first: macOS and iOS commonly produce NFD, which byte comparison
// or simple lowercasing does not consider equal to NFC.
func Normalize(s string) string {
	if norm.NFC.IsNormalString(s) {
		return s
	}
	return norm.NFC.String(s)
}

// FoldQuery normalizes a query and returns its simple case-folded runes. The
// folded runes are the second return value; the first is the normalized query
// to use for an exact strings.Index fast path.
//
// It uses simple folding, not full case folding: it maps the Greek final sigma
// ς to σ, but does not expand ß to ss or ligatures. Those are documented
// limitations, not silent mismatches for ordinary accented text.
func FoldQuery(query string) (string, []rune) {
	query = Normalize(query)
	lower := []rune(strings.ToLower(query))
	for i, r := range lower {
		lower[i] = foldRune(r)
	}
	return query, lower
}

// foldRune is unicode.ToLower plus the Greek final-sigma equivalence.
func foldRune(r rune) rune {
	r = unicode.ToLower(r)
	if r == 'ς' {
		return 'σ'
	}
	return r
}

// IndexFold finds query inside content case-insensitively, returning the byte
// offset in content or -1. content must already be NFC-normalized (use
// Normalize); queryLowerRunes must come from FoldQuery. It avoids allocating a
// lowercased copy of content, which matters because conversations can be
// large.
func IndexFold(content, query string, queryLowerRunes []rune) int {
	if len(queryLowerRunes) == 0 {
		return -1
	}
	if idx := strings.Index(content, query); idx >= 0 {
		return idx
	}

	for start := 0; start < len(content); {
		matched := true
		i := start
		for k := 0; k < len(queryLowerRunes); k++ {
			if i >= len(content) {
				matched = false
				break
			}
			r, size := utf8.DecodeRuneInString(content[i:])
			if foldRune(r) != queryLowerRunes[k] {
				matched = false
				break
			}
			i += size
		}
		if matched {
			return start
		}
		_, size := utf8.DecodeRuneInString(content[start:])
		start += size
	}
	return -1
}
