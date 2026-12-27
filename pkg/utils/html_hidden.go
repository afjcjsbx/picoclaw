package utils

import (
	"strconv"
	"strings"
)

var hiddenClassTokens = map[string]bool{
	"visually-hidden":    true,
	"sr-only":            true,
	"screen-reader-only": true,
	"screen-reader-text": true,
	"skip-link":          true,
	"skip-button":        true,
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
// content: display:none, visibility:hidden, opacity:0, zero font-size or
// dimensions, mso-hide:all, a zero clip rect, or a large negative offscreen
// offset with absolute/fixed positioning.
func IsHiddenStyle(style string) bool {
	if strings.TrimSpace(style) == "" {
		return false
	}
	positioned := false
	offscreenOffset := false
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
		case "opacity", "font-size", "width", "height", "max-width", "max-height":
			if cssNumberIsZero(value) {
				return true
			}
		case "mso-hide":
			if value == "all" {
				return true
			}
		case "clip":
			if strings.ReplaceAll(value, " ", "") == "rect(0,0,0,0)" ||
				strings.ReplaceAll(value, " ", "") == "rect(0px,0px,0px,0px)" {
				return true
			}
		case "clip-path":
			if value == "inset(50%)" || value == "inset(100%)" {
				return true
			}
		case "position":
			if value == "absolute" || value == "fixed" {
				positioned = true
			}
		case "left", "top", "margin-left", "margin-top":
			if cssLargeNegativeOffset(value) {
				offscreenOffset = true
			}
		case "text-indent":
			if cssLargeNegativeOffset(value) {
				return true
			}
		}
	}
	return positioned && offscreenOffset
}

func cssNumberIsZero(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	i := 0
	if value[i] == '+' || value[i] == '-' {
		i++
	}
	digits := 0
	for i < len(value) && value[i] >= '0' && value[i] <= '9' {
		i++
		digits++
	}
	if i < len(value) && value[i] == '.' {
		i++
		for i < len(value) && value[i] >= '0' && value[i] <= '9' {
			i++
			digits++
		}
	}
	if digits == 0 {
		return false
	}
	number, err := strconv.ParseFloat(value[:i], 64)
	if err != nil || number != 0 {
		return false
	}
	unit := strings.TrimSpace(value[i:])
	if unit == "" || unit == "%" {
		return true
	}
	for j := 0; j < len(unit); j++ {
		if unit[j] < 'a' || unit[j] > 'z' {
			return false
		}
	}
	return true
}

func cssLargeNegativeOffset(value string) bool {
	value = strings.TrimSpace(value)
	if len(value) < 2 || value[0] != '-' {
		return false
	}
	digits := 0
	for i := 1; i < len(value); i++ {
		c := value[i]
		if c >= '0' && c <= '9' {
			digits++
			continue
		}
		if c == '.' {
			continue
		}
		break
	}
	return digits >= 4
}
