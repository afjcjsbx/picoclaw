package textutil

import (
	"testing"
)

func TestIndexFold(t *testing.T) {
	tests := []struct {
		name, content, query string
		want                 int
	}{
		{"exact", "hello world", "world", 6},
		{"case insensitive", "Hello WORLD", "world", 6},
		{"unicode", "ça va très bien", "TRÈS", 7},
		{"no match", "hello", "xyz", -1},
		{"empty content", "", "a", -1},
		{"query longer than content", "ab", "abc", -1},
		{"nfd content nfc query", "cafe\u0301", "café", 0},
		{"nfc content nfd query", "café", "cafe\u0301", 0},
		{"greek final sigma query", "ΟΔΥΣΣΕΥΣ", "οδυσσευς", 0},
		{"greek normal sigma query", "οδυσσευσ", "οδυσσευς", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content := Normalize(tt.content)
			query, lower := FoldQuery(tt.query)
			got := IndexFold(content, query, lower)
			if got != tt.want {
				t.Fatalf("IndexFold(%q, %q) = %d, want %d", content, query, got, tt.want)
			}
		})
	}
}

func TestIndexFoldEmptyQuery(t *testing.T) {
	if got := IndexFold("abc", "", nil); got != -1 {
		t.Fatalf("empty query = %d, want -1", got)
	}
}

func TestFoldQueryNormalizes(t *testing.T) {
	query, lower := FoldQuery("cafe\u0301")
	if query != "café" {
		t.Fatalf("query = %q, want NFC %q", query, "café")
	}
	if string(lower) != "café" {
		t.Fatalf("lower = %q", string(lower))
	}
}
