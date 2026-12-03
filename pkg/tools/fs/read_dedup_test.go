package fstools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

func dedupTestContext(session string) context.Context {
	return toolshared.WithToolSessionContext(context.Background(), "agent", session, nil)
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

	key := "key"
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
	key := "key"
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
	key := readDedupKey(ctx, "bytes", "notes.txt", 0, 10, 10, nil)
	if key != "" {
		t.Fatalf("key without file info = %q, want empty", key)
	}
	cache := newReadDedup()
	cache.record(key)
	for i := 0; i < 3; i++ {
		if status, _ := cache.lookup(key); status != readDedupNone {
			t.Fatalf("lookup %d = %v, want none", i, status)
		}
	}
}
