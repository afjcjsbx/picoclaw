package toolshared

import "github.com/afjcjsbx/picoclaw/pkg/textutil"

// HasInvisibleUnicode reports whether s contains an invisible format rune.
func HasInvisibleUnicode(s string) bool {
	return textutil.HasInvisibleUnicode(s)
}

// StripInvisibleUnicode removes invisible format runes from s. It preserves
// zero-width joiners/non-joiners and variation selectors used by emoji and
// several scripts. It returns s unchanged (without allocating) when there is
// nothing to remove.
func StripInvisibleUnicode(s string) string {
	return textutil.StripInvisibleUnicode(s)
}

// StripInvisibleUnicodeDeep applies StripInvisibleUnicode to every string
// reachable from value through map[string]any, []any, and []string values. It
// returns value itself when nothing changed, so a clean structure keeps its
// identity (and therefore its wire bytes and prompt-cache prefix).
func StripInvisibleUnicodeDeep(value any) any {
	cleaned, _ := stripInvisibleUnicodeDeep(value)
	return cleaned
}

func stripInvisibleUnicodeDeep(value any) (any, bool) {
	switch v := value.(type) {
	case string:
		cleaned := StripInvisibleUnicode(v)
		return cleaned, cleaned != v
	case map[string]any:
		changed := false
		out := make(map[string]any, len(v))
		for key, item := range v {
			cleaned, itemChanged := stripInvisibleUnicodeDeep(item)
			out[key] = cleaned
			changed = changed || itemChanged
		}
		if !changed {
			return v, false
		}
		return out, true
	case []any:
		changed := false
		out := make([]any, len(v))
		for i, item := range v {
			cleaned, itemChanged := stripInvisibleUnicodeDeep(item)
			out[i] = cleaned
			changed = changed || itemChanged
		}
		if !changed {
			return v, false
		}
		return out, true
	case []string:
		changed := false
		out := make([]string, len(v))
		for i, item := range v {
			cleaned := StripInvisibleUnicode(item)
			out[i] = cleaned
			changed = changed || cleaned != item
		}
		if !changed {
			return v, false
		}
		return out, true
	default:
		return value, false
	}
}
