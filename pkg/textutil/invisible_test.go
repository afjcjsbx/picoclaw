package textutil

import "testing"

func TestInvisibleUnicodeExpandedSet(t *testing.T) {
	in := "a\u200Bb\u2060c\uFEFFd\u00ADe\u034Ff\u061Cg\U000E0073h"
	if !HasInvisibleUnicode(in) {
		t.Fatal("expected invisible runes to be detected")
	}
	if got := StripInvisibleUnicode(in); got != "abcdefgh" {
		t.Fatalf("StripInvisibleUnicode() = %q, want abcdefgh", got)
	}
	// ZWJ emoji sequences and ZWNJ must survive normal text sanitization.
	for _, keep := range []string{"\U0001F468\u200D\U0001F469", "caf\u200Ce"} {
		if got := StripInvisibleUnicode(keep); got != keep {
			t.Fatalf("StripInvisibleUnicode(%q) = %q, want preserved", keep, got)
		}
	}
}
