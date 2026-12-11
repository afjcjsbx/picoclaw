package textutil

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// IndexFold finds query inside content case-insensitively, returning the byte
// offset in content or -1. queryLowerRunes is the lowercased query as runes,
// computed once by the caller so scanning many messages does not repeat it. It
// avoids allocating a lowercased copy of content, which matters because
// conversations can be large.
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
			if unicode.ToLower(r) != queryLowerRunes[k] {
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
