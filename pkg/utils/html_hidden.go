package utils

import "strings"

var hiddenClassTokens = map[string]bool{
	"visually-hidden":    true,
	"sr-only":            true,
	"screen-reader-only": true,
	"screen-reader-text": true,
	"skip-link":          true,
	"skip-button":        true,
}

// IsHiddenClassToken reports whether an already lowercased class token is
// conventionally used to hide accessibility text from visual rendering.
func IsHiddenClassToken(token string) bool {
	return hiddenClassTokens[token]
}

// IsHiddenClass reports whether class contains a token conventionally used to
// hide accessibility text from visual rendering.
func IsHiddenClass(class string) bool {
	for _, token := range strings.Fields(strings.ToLower(class)) {
		if hiddenClassTokens[token] {
			return true
		}
	}
	return false
}

// IsHiddenStyle reports whether an inline CSS style hides its element's
// content via display:none, visibility:hidden/collapse, or opacity:0.
func IsHiddenStyle(style string) bool {
	if strings.TrimSpace(style) == "" {
		return false
	}
	for _, decl := range strings.Split(style, ";") {
		prop, value, ok := strings.Cut(decl, ":")
		if !ok {
			continue
		}
		prop = strings.ToLower(strings.TrimSpace(prop))
		value = strings.ToLower(strings.TrimSpace(value))
		if cut := strings.Index(value, "!important"); cut >= 0 {
			value = strings.TrimSpace(value[:cut])
		}
		switch prop {
		case "display":
			if value == "none" {
				return true
			}
		case "visibility":
			if value == "hidden" || value == "collapse" {
				return true
			}
		case "opacity":
			if cssValueIsZero(value) {
				return true
			}
		}
	}
	return false
}

func cssValueIsZero(value string) bool {
	value = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(value), "%"))
	if value == "" {
		return false
	}
	dot := false
	digits := 0
	for i := 0; i < len(value); i++ {
		c := value[i]
		if i == 0 && (c == '+' || c == '-') {
			continue
		}
		if c == '.' && !dot {
			dot = true
			continue
		}
		if c != '0' {
			return false
		}
		digits++
	}
	return digits > 0
}
