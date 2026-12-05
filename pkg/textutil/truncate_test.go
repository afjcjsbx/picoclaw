package textutil

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateRunes(t *testing.T) {
	for _, tt := range []struct {
		s    string
		max  int
		want string
	}{
		{"", 0, ""},
		{"abc", 3, "abc"},
		{"abc", 2, "ab..."},
		{"é🙂z", 2, "é🙂..."},
		{"abc", 0, "..."},
	} {
		if got := TruncateRunes(tt.s, tt.max); got != tt.want {
			t.Errorf("TruncateRunes(%q, %d) = %q, want %q", tt.s, tt.max, got, tt.want)
		}
	}
}

func TestTruncateRunesWithSuffix(t *testing.T) {
	if got := TruncateRunesWithSuffix("abcdef", 3, "…"); got != "abc…" {
		t.Fatalf("TruncateRunesWithSuffix = %q, want %q", got, "abc…")
	}
	if got := TruncateRunesWithSuffix("abc", 3, "…"); got != "abc" {
		t.Fatalf("exact fit changed: %q", got)
	}
}

func TestTruncateRunesTotal(t *testing.T) {
	for _, tt := range []struct {
		name string
		s    string
		max  int
		want string
	}{
		{"short", "hi", 10, "hi"},
		{"exact", "hello", 5, "hello"},
		{"ellipsis counted", "hello world", 8, "hello..."},
		{"one char plus ellipsis", "abcdef", 4, "a..."},
		{"no ellipsis when budget is 3", "abcdef", 3, "abc"},
		{"no ellipsis when budget is 2", "abcdef", 2, "ab"},
		{"no ellipsis when budget is 1", "abcdef", 1, "a"},
		{"zero budget", "hello", 0, ""},
		{"negative budget", "hello", -1, ""},
		{"empty", "", 5, ""},
		{"unicode cut", "🙂🙁🙂🙃🙂", 4, "🙂..."},
		{"multibyte fits by runes", "日本語", 5, "日本語"},
		{"multibyte exceeds runes", "日本語が好き", 4, "日..."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := TruncateRunesTotal(tt.s, tt.max); got != tt.want {
				t.Errorf("TruncateRunesTotal(%q, %d) = %q, want %q", tt.s, tt.max, got, tt.want)
			}
		})
	}
}

func TestTruncateBytes(t *testing.T) {
	if got := TruncateBytes("hello", 10); got != "hello" {
		t.Fatalf("short string changed: %q", got)
	}
	if got := TruncateBytes("hello", 0); got != "" {
		t.Fatalf("zero budget = %q, want empty", got)
	}
	if got := TruncateBytes("hello", -1); got != "" {
		t.Fatalf("negative budget = %q, want empty", got)
	}

	in := strings.Repeat("会", 1000) // 3000 bytes; a 2048-byte cut lands mid-rune
	out := TruncateBytes(in, 2048)
	if len(out) > 2048 {
		t.Fatalf("len(out) = %d, want <= 2048", len(out))
	}
	if !utf8.ValidString(out) {
		t.Fatalf("TruncateBytes produced invalid UTF-8")
	}
}

func TestTrimPartialUTF8SuffixAndPrefix(t *testing.T) {
	full := []byte("日本語")
	suffix := TrimPartialUTF8Suffix(append([]byte{}, full[:4]...)) // cuts the second rune
	if string(suffix) != "日" {
		t.Fatalf("suffix = %q, want %q", suffix, "日")
	}
	prefix := TrimPartialUTF8Prefix(append([]byte{}, full[1:]...)) // starts mid-rune
	if string(prefix) != "本語" {
		t.Fatalf("prefix = %q, want %q", prefix, "本語")
	}

	replacement := []byte("\uFFFD")
	if got := TrimPartialUTF8Suffix(replacement); string(got) != "\uFFFD" {
		t.Fatalf("deliberate U+FFFD was trimmed: %q", got)
	}
	if got := TrimPartialUTF8Prefix(replacement); string(got) != "\uFFFD" {
		t.Fatalf("deliberate U+FFFD was trimmed: %q", got)
	}
}

func TestTruncateHeadTailNoCutWhenItFits(t *testing.T) {
	text := "short output"
	got, cut := TruncateHeadTail(text, 100, "MID")
	if cut {
		t.Fatalf("expected no truncation, got %q", got)
	}
	if got != text {
		t.Fatalf("expected text unchanged, got %q", got)
	}
	if got, cut := TruncateHeadTail(text, len(text), "MID"); cut || got != text {
		t.Fatalf("expected exact fit to stay unchanged, got cut=%v %q", cut, got)
	}
	if got, cut := TruncateHeadTail(text, 0, "MID"); cut || got != text {
		t.Fatalf("expected maxRunes=0 to disable truncation, got cut=%v %q", cut, got)
	}
}

func TestTruncateHeadTailMarker(t *testing.T) {
	text := strings.Repeat("ab", 5000) // 10,000 runes
	got, cut := TruncateHeadTail(text, 1000, " […] ")
	if !cut {
		t.Fatal("expected truncation")
	}
	want := strings.Repeat("ab", 200) + " […] " + strings.Repeat("ab", 300)
	if got != want {
		t.Fatalf("unexpected truncation output:\n got: %q\nwant: %q", got, want)
	}
}

func TestTruncateHeadTailLabel(t *testing.T) {
	text := strings.Repeat("ab", 5000) // 10,000 runes
	got, cut := TruncateHeadTailLabel(text, 1000, "OUTPUT")
	if !cut {
		t.Fatal("expected truncation")
	}

	want := strings.Repeat("ab", 200) + // 40% head = 400 runes
		"\n\n... [OUTPUT TRUNCATED - 9,000 chars omitted out of 10,000 total] ...\n\n" +
		strings.Repeat("ab", 300) // 60% tail = 600 runes
	if got != want {
		t.Fatalf("unexpected truncation output:\n got: %q\nwant: %q", got, want)
	}
}

func TestTruncateHeadTailRuneSafe(t *testing.T) {
	text := strings.Repeat("è", 100) // 2-byte runes
	got, cut := TruncateHeadTailLabel(text, 10, "CONTENT")
	if !cut {
		t.Fatal("expected truncation")
	}
	if !utf8.ValidString(got) {
		t.Fatalf("expected valid UTF-8, got %q", got)
	}
	if !strings.Contains(got, "[CONTENT TRUNCATED - 90 chars omitted out of 100 total]") {
		t.Fatalf("missing notice in %q", got)
	}
	if !strings.HasPrefix(got, strings.Repeat("è", 4)) { // 40% of 10 = 4 runes
		t.Fatalf("missing head in %q", got)
	}
	if !strings.HasSuffix(got, strings.Repeat("è", 6)) { // 60% of 10 = 6 runes
		t.Fatalf("missing tail in %q", got)
	}
}

func TestTruncateHeadTailWithBoundsMatch(t *testing.T) {
	for _, text := range []string{strings.Repeat("ab", 5000), strings.Repeat("è", 100)} {
		got, headEnd, tailStart, cut := truncateHeadTailWithBounds(text, 10, "MID")
		if !cut {
			t.Fatal("expected truncation")
		}
		if !strings.HasPrefix(got, text[:headEnd]) || !strings.HasSuffix(got, text[tailStart:]) {
			t.Fatalf("bounds %d,%d do not match the kept head/tail of %q", headEnd, tailStart, got)
		}
		if headEnd >= tailStart {
			t.Fatalf("expected an omitted middle, got head %d tail %d", headEnd, tailStart)
		}
	}
	if _, _, _, ok := truncateHeadTailWithBounds("short", 100, "MID"); ok {
		t.Fatal("expected no bounds when the text fits")
	}
	if _, _, _, ok := truncateHeadTailWithBounds("short", 0, "MID"); ok {
		t.Fatal("expected no bounds when truncation is disabled")
	}
}

func TestRunePrefixAndSuffix(t *testing.T) {
	if got := RunePrefix("日本語", 2); got != "日本" {
		t.Fatalf("RunePrefix = %q, want %q", got, "日本")
	}
	if got := RunePrefix("日本語", 10); got != "日本語" {
		t.Fatalf("RunePrefix overshoot = %q", got)
	}
	if got := RunePrefix("日本語", 0); got != "" {
		t.Fatalf("RunePrefix(0) = %q", got)
	}
	if got := RuneSuffix("日本語", 2); got != "本語" {
		t.Fatalf("RuneSuffix = %q, want %q", got, "本語")
	}
	if got := RuneSuffix("日本語", 10); got != "日本語" {
		t.Fatalf("RuneSuffix overshoot = %q", got)
	}
	if got := RuneSuffix("日本語", 0); got != "" {
		t.Fatalf("RuneSuffix(0) = %q", got)
	}
}

func TestFormatCount(t *testing.T) {
	cases := map[int]string{
		0:       "0",
		5:       "5",
		999:     "999",
		1000:    "1,000",
		48166:   "48,166",
		1234567: "1,234,567",
	}
	for n, want := range cases {
		if got := formatCount(n); got != want {
			t.Errorf("formatCount(%d) = %q, want %q", n, got, want)
		}
	}
}
