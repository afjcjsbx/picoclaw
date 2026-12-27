package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRenderFallsBackWhenOverrideMissing(t *testing.T) {
	t.Setenv("PICOCLAW_HOME", t.TempDir())

	got := Render("compaction", "Hello {{name}}!", map[string]string{"name": "world"})
	if got != "Hello world!" {
		t.Fatalf("Render() = %q, want %q", got, "Hello world!")
	}
}

func TestRenderUsesOverrideAndSubstitutesVariables(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PICOCLAW_HOME", home)
	promptDir := filepath.Join(home, "prompts")
	if err := os.MkdirAll(promptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(promptDir, "compaction.md"),
		[]byte("CUSTOM\n{{conversation}}\nFOCUS={{focus}}\n{{unknown}}"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	got := Render("compaction", "default", map[string]string{
		"conversation": "user: hi",
		"focus":        "tests",
	})
	if got != "CUSTOM\nuser: hi\nFOCUS=tests\n{{unknown}}" {
		t.Fatalf("Render() = %q", got)
	}
}

func TestRenderIsCachedUntilMtimeChanges(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PICOCLAW_HOME", home)
	promptDir := filepath.Join(home, "prompts")
	if err := os.MkdirAll(promptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(promptDir, "tool_discovery.md")
	if err := os.WriteFile(path, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	originalTime := info.ModTime()

	if got := Render("tool_discovery", "default", nil); got != "v1" {
		t.Fatalf("first Render() = %q, want v1", got)
	}

	// Rewrite with the same size and restored mtime: the cached content stays.
	if err := os.WriteFile(path, []byte("v2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, originalTime, originalTime); err != nil {
		t.Fatal(err)
	}
	if got := Render("tool_discovery", "default", nil); got != "v1" {
		t.Fatalf("Render() after same-mtime rewrite = %q, want cached v1", got)
	}

	// Changing mtime invalidates the cache.
	newTime := originalTime.Add(2 * time.Second)
	if err := os.Chtimes(path, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	if got := Render("tool_discovery", "default", nil); got != "v2" {
		t.Fatalf("Render() after mtime change = %q, want v2", got)
	}
}

func TestReadCachedBoundsFileAndHandlesRemoval(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "guardrails.md")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 32)), 0o600); err != nil {
		t.Fatal(err)
	}

	got, ok := ReadCached(path, 16)
	if !ok || len(got) != 16 {
		t.Fatalf("ReadCached() = %q (%v), want 16 bytes", got, ok)
	}
	// A smaller cap on the cached copy truncates without re-reading.
	got, ok = ReadCached(path, 8)
	if !ok || len(got) != 8 {
		t.Fatalf("ReadCached() with smaller cap = %q (%v), want 8 bytes", got, ok)
	}
	// A larger cap re-reads because the cached copy was truncated.
	got, ok = ReadCached(path, 32)
	if !ok || len(got) != 32 {
		t.Fatalf("ReadCached() with larger cap = %q (%v), want 32 bytes", got, ok)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, ok := ReadCached(path, 16); ok {
		t.Fatal("ReadCached() returned ok for removed file")
	}
}
