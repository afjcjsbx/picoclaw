package fstools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func dedupTestContext(session string) context.Context {
	return toolshared.WithToolSessionContext(context.Background(), "agent", session, nil)
}

// testReadDedupKey is a valid key for cache-only tests: a read always has a
// path, and the path is what makes a key valid.
func testReadDedupKey() readDedupKey {
	return readDedupKey{session: "session", path: "notes.txt"}
}

func TestReadFileLinesTool_DedupStubBlockAndFileChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(path, []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := NewReadFileLinesTool(dir, false, MaxReadFileSize, DefaultReadFileMaxLines, DefaultReadFileMaxLineLength)
	ctx := dedupTestContext("session-a")
	args := map[string]any{"path": path}

	first := tool.Execute(ctx, args)
	if first.IsError || !strings.Contains(first.ForLLM, "one") {
		t.Fatalf("first read = %q", first.ForLLM)
	}
	second := tool.Execute(ctx, args)
	if second.IsError || !strings.Contains(second.ForLLM, "read_file: unchanged") {
		t.Fatalf("second read = %q, want unchanged stub", second.ForLLM)
	}
	third := tool.Execute(ctx, args)
	if third.IsError || !strings.Contains(third.ForLLM, "BLOCKED") {
		t.Fatalf("third read = %q, want BLOCKED", third.ForLLM)
	}

	// A different range is progress, not a repeated read.
	other := tool.Execute(ctx, map[string]any{"path": path, "start_line": 2})
	if other.IsError || !strings.Contains(other.ForLLM, "two") {
		t.Fatalf("different range = %q, want content", other.ForLLM)
	}

	// Changing the file invalidates the cached version.
	if err := os.WriteFile(path, []byte("one\ntwo\nthree\nfour\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	changed := tool.Execute(ctx, args)
	if changed.IsError || !strings.Contains(changed.ForLLM, "four") {
		t.Fatalf("read after change = %q, want fresh content", changed.ForLLM)
	}
}

func TestReadFileTool_DedupIsPerSession(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "data.txt")
	if err := os.WriteFile(path, []byte("payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := NewReadFileTool(dir, false, MaxReadFileSize)
	args := map[string]any{"path": path}

	tool.Execute(dedupTestContext("session-a"), args)
	tool.Execute(dedupTestContext("session-a"), args)
	stub := tool.Execute(dedupTestContext("session-a"), args)
	if !strings.Contains(stub.ForLLM, "BLOCKED") {
		t.Fatalf("third read in session-a = %q, want BLOCKED", stub.ForLLM)
	}

	other := tool.Execute(dedupTestContext("session-b"), args)
	if strings.Contains(other.ForLLM, "BLOCKED") || strings.Contains(other.ForLLM, "read_file: unchanged") {
		t.Fatalf("session-b inherited session-a dedup: %q", other.ForLLM)
	}
}

func TestReadDedupExpires(t *testing.T) {
	cache := newReadDedup()
	now := time.Unix(1000, 0)
	cache.now = func() time.Time { return now }

	key := testReadDedupKey()
	if status, _ := cache.lookup(key); status != readDedupNone {
		t.Fatalf("first lookup = %v, want none", status)
	}
	cache.record(key)
	now = now.Add(readDedupTTL / 2)
	if status, _ := cache.lookup(key); status != readDedupStub {
		t.Fatalf("repeat lookup = %v, want stub", status)
	}
	now = now.Add(readDedupTTL + time.Second)
	if status, _ := cache.lookup(key); status != readDedupNone {
		t.Fatalf("expired lookup = %v, want none", status)
	}
}

func TestReadDedupStaysBlockedPastByteRange(t *testing.T) {
	cache := newReadDedup()
	key := testReadDedupKey()
	cache.record(key)
	for i := 1; i <= 600; i++ {
		status, hits := cache.lookup(key)
		if i >= readDedupBlockHits && status != readDedupBlock {
			t.Fatalf("lookup %d = %v, want block", i, status)
		}
		if hits != i {
			t.Fatalf("lookup %d reported %d hits", i, hits)
		}
	}
}

func TestReadDedupSkippedWithoutFileVersion(t *testing.T) {
	ctx := dedupTestContext("session-a")
	key := newReadDedupKey(ctx, "bytes", "notes.txt", 0, 10, 10, nil)
	if key.valid() {
		t.Fatalf("key without file info = %+v, want invalid", key)
	}
	cache := newReadDedup()
	cache.record(key)
	for i := 0; i < 3; i++ {
		if status, _ := cache.lookup(key); status != readDedupNone {
			t.Fatalf("lookup %d = %v, want none", i, status)
		}
	}
}

func TestReadDedupRepeatsDoNotExtendTTL(t *testing.T) {
	cache := newReadDedup()
	now := time.Unix(1000, 0)
	cache.now = func() time.Time { return now }

	key := testReadDedupKey()
	cache.record(key)
	// A model that keeps repeating the read must not keep the entry alive: the
	// TTL runs from the read, not from the latest repeat.
	for _, step := range []time.Duration{readDedupTTL / 2, readDedupTTL / 3} {
		now = now.Add(step)
		if status, _ := cache.lookup(key); status == readDedupNone {
			t.Fatalf("lookup at +%v = none, want a repeat", step)
		}
	}
	now = now.Add(readDedupTTL / 4) // past the TTL of the original read
	if status, _ := cache.lookup(key); status != readDedupNone {
		t.Fatalf("lookup past the TTL of the read = %v, want none", status)
	}
}

func TestReadFileTools_ForgetReadsAllowsAnotherRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(path, []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tools := map[string]interface {
		Execute(ctx context.Context, args map[string]any) *ToolResult
		ForgetReads(sessionKey string)
	}{
		"bytes": NewReadFileTool(dir, false, MaxReadFileSize),
		"lines": NewReadFileLinesTool(
			dir, false, MaxReadFileSize, DefaultReadFileMaxLines, DefaultReadFileMaxLineLength,
		),
		"auto": NewReadFileAutoTool(
			dir, false, MaxReadFileSize, DefaultReadFileMaxLines, DefaultReadFileMaxLineLength,
		),
	}
	for name, tool := range tools {
		t.Run(name, func(t *testing.T) {
			a, b := dedupTestContext("session-a"), dedupTestContext("session-b")
			args := map[string]any{"path": path}
			for _, ctx := range []context.Context{a, b} {
				tool.Execute(ctx, args)
				if stub := tool.Execute(ctx, args); !strings.Contains(stub.ForLLM, "unchanged") {
					t.Fatalf("repeat = %q, want the unchanged stub", stub.ForLLM)
				}
			}

			tool.ForgetReads("session-a")

			if got := tool.Execute(a, args); strings.Contains(got.ForLLM, "unchanged") ||
				strings.Contains(got.ForLLM, "BLOCKED") || !strings.Contains(got.ForLLM, "one") {
				t.Fatalf("read after forgetting = %q, want the content again", got.ForLLM)
			}
			if got := tool.Execute(b, args); !strings.Contains(got.ForLLM, "BLOCKED") {
				t.Fatalf("other session = %q, want its dedup state kept", got.ForLLM)
			}
		})
	}
}
