package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func collectLines(t *testing.T, path string, skip int) (map[int]string, bool) {
	t.Helper()
	got := map[int]string{}
	found, err := EachSessionLine(path, skip, func(i int, line []byte) bool {
		got[i] = string(line)
		return true
	})
	if err != nil {
		t.Fatalf("EachSessionLine: %v", err)
	}
	return got, found
}

func TestEachSessionLineSkipAndBlankLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	// Blank lines are not counted, so skip=1 drops only "a" and "b" is ordinal 0.
	writeFile(t, path, "a\n\nb\n\n{broken\nc\n")

	got, found := collectLines(t, path, 1)
	if !found {
		t.Fatal("found = false for an existing file")
	}
	// A corrupt line still takes an ordinal: callers decide what to emit.
	want := map[int]string{0: "b", 1: "{broken", 2: "c"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i, line := range want {
		if got[i] != line {
			t.Fatalf("line %d = %q, want %q", i, got[i], line)
		}
	}
}

func TestEachSessionLineStopsEarly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeFile(t, path, "a\nb\nc\n")

	visited := 0
	found, err := EachSessionLine(path, 0, func(int, []byte) bool {
		visited++
		return false
	})
	if err != nil || !found || visited != 1 {
		t.Fatalf("found=%v err=%v visited=%d, want true nil 1", found, err, visited)
	}
}

func TestEachSessionLineMissingFile(t *testing.T) {
	found, err := EachSessionLine(filepath.Join(t.TempDir(), "nope.jsonl"), 0,
		func(int, []byte) bool { return true })
	if err != nil || found {
		t.Fatalf("found=%v err=%v, want false nil", found, err)
	}
}

func TestEachSessionLineTooLong(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeFile(t, path, strings.Repeat("x", maxLineSize+1)+"\n")

	found, err := EachSessionLine(path, 0, func(int, []byte) bool { return true })
	if err == nil || !found {
		t.Fatalf("found=%v err=%v, want true and an error", found, err)
	}
}

func TestEachSessionMeta(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "one.meta.json"), `{"key":"k1","summary":"s1"}`)
	writeFile(t, filepath.Join(dir, "bad.meta.json"), `{not json`)
	writeFile(t, filepath.Join(dir, "nokey.meta.json"), `{"summary":"x"}`)
	writeFile(t, filepath.Join(dir, "one.jsonl"), "{}\n")

	got := map[string]string{}
	err := EachSessionMeta(dir, func(stem string, meta SessionMeta) bool {
		got[stem] = meta.Key
		return true
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["one"] != "k1" {
		t.Fatalf("got %v, want only one=k1", got)
	}

	if err := EachSessionMeta(filepath.Join(dir, "missing"), func(string, SessionMeta) bool {
		t.Fatal("callback on a missing directory")
		return true
	}); err != nil {
		t.Fatalf("missing dir: %v", err)
	}
}
