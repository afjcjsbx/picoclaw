package textutil

import (
	"strings"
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
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := IndexFold(tt.content, tt.query, []rune(strings.ToLower(tt.query)))
			if got != tt.want {
				t.Fatalf("IndexFold(%q, %q) = %d, want %d", tt.content, tt.query, got, tt.want)
			}
		})
	}
}

func TestIndexFoldEmptyQuery(t *testing.T) {
	if got := IndexFold("abc", "", nil); got != -1 {
		t.Fatalf("empty query = %d, want -1", got)
	}
}
