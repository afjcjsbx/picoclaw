package fstools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func ledgerTestContext(session string) context.Context {
	return toolshared.WithToolSessionContext(context.Background(), "main", session, nil)
}

func TestWriteFileExistingRequiresCurrentFullRead(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "note.txt")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := ledgerTestContext("ledger-require-read")
	writeTool := NewWriteFileTool(workspace, true)

	res := writeTool.Execute(ctx, map[string]any{
		"path": "note.txt", "content": "replaced", "overwrite": true,
	})
	if !res.IsError || !strings.Contains(res.ForLLM, "read_before_write") ||
		!strings.Contains(res.ForLLM, "read_file") {
		t.Fatalf("overwrite without read = %+v, want read_before_write error with read_file hint", res)
	}
	if got, _ := os.ReadFile(path); string(got) != "original" {
		t.Fatalf("refused overwrite changed file: %q", got)
	}

	readTool := NewReadFileTool(workspace, true, MaxReadFileSize)
	if readRes := readTool.Execute(ctx, map[string]any{"path": "note.txt"}); readRes.IsError {
		t.Fatalf("read_file failed: %s", readRes.ForLLM)
	}
	res = writeTool.Execute(ctx, map[string]any{
		"path": "note.txt", "content": "replaced", "overwrite": true,
	})
	if res.IsError {
		t.Fatalf("overwrite after read failed: %s", res.ForLLM)
	}
	if got, _ := os.ReadFile(path); string(got) != "replaced" {
		t.Fatalf("file content = %q, want replaced", got)
	}
}

func TestWriteFileRejectsStaleReadAfterFileChanged(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "note.txt")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := ledgerTestContext("ledger-stale-read")
	if res := NewReadFileTool(workspace, true, MaxReadFileSize).Execute(
		ctx, map[string]any{"path": "note.txt"},
	); res.IsError {
		t.Fatalf("read_file failed: %s", res.ForLLM)
	}
	// External change after the read: the ledger snapshot no longer matches.
	if err := os.WriteFile(path, []byte("changed externally"), 0o600); err != nil {
		t.Fatal(err)
	}

	res := NewWriteFileTool(workspace, true).Execute(ctx, map[string]any{
		"path": "note.txt", "content": "replaced", "overwrite": true,
	})
	if !res.IsError || !strings.Contains(res.ForLLM, "read_before_write") {
		t.Fatalf("stale overwrite = %+v, want read_before_write error", res)
	}
	if got, _ := os.ReadFile(path); string(got) != "changed externally" {
		t.Fatalf("stale overwrite changed file: %q", got)
	}
}

func TestWriteFilePartialReadDoesNotAuthorizeOverwrite(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "note.txt")
	if err := os.WriteFile(path, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := ledgerTestContext("ledger-partial-read")
	readTool := NewReadFileTool(workspace, true, MaxReadFileSize)
	if res := readTool.Execute(ctx, map[string]any{
		"path": "note.txt", "offset": 0, "length": 3,
	}); res.IsError {
		t.Fatalf("partial read failed: %s", res.ForLLM)
	}
	res := NewWriteFileTool(workspace, true).Execute(ctx, map[string]any{
		"path": "note.txt", "content": "replaced", "overwrite": true,
	})
	if !res.IsError || !strings.Contains(res.ForLLM, "read_before_write") {
		t.Fatalf("overwrite after partial read = %+v, want refusal", res)
	}
	if readRes := readTool.Execute(ctx, map[string]any{"path": "note.txt"}); readRes.IsError {
		t.Fatalf("full read failed: %s", readRes.ForLLM)
	}
	res = NewWriteFileTool(workspace, true).Execute(ctx, map[string]any{
		"path": "note.txt", "content": "replaced", "overwrite": true,
	})
	if res.IsError {
		t.Fatalf("overwrite after full read failed: %s", res.ForLLM)
	}
}

func TestEditFileFailureSuggestsReadFile(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "note.txt")
	if err := os.WriteFile(path, []byte("hello world"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := NewEditFileTool(workspace, true)

	res := tool.Execute(context.Background(), map[string]any{
		"path": "note.txt", "old_text": "missing", "new_text": "x",
	})
	if !res.IsError || !strings.Contains(res.ForLLM, "read_file") {
		t.Fatalf("replace failure = %+v, want read_file hint", res)
	}
	res = tool.Execute(context.Background(), map[string]any{
		"path":  "note.txt",
		"patch": "*** Begin Patch\n*** Update File: note.txt\n@@\n-not-there\n+x\n*** End Patch",
	})
	if !res.IsError || !strings.Contains(res.ForLLM, "read_file") {
		t.Fatalf("patch failure = %+v, want read_file hint", res)
	}
}

func TestEditFileMarksCurrentFileForFollowingWrite(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "note.txt")
	if err := os.WriteFile(path, []byte("hello world"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := ledgerTestContext("ledger-edit-marks")
	if res := NewEditFileTool(workspace, true).Execute(ctx, map[string]any{
		"path": "note.txt", "old_text": "world", "new_text": "there",
	}); res.IsError {
		t.Fatalf("edit_file failed: %s", res.ForLLM)
	}
	res := NewWriteFileTool(workspace, true).Execute(ctx, map[string]any{
		"path": "note.txt", "content": "replaced", "overwrite": true,
	})
	if res.IsError {
		t.Fatalf("overwrite after edit_file failed: %s", res.ForLLM)
	}
}

func TestForgetReadsDropsLedgerAuthorization(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "note.txt")
	if err := os.WriteFile(path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := ledgerTestContext("ledger-forget")
	readTool := NewReadFileTool(workspace, true, MaxReadFileSize)
	if res := readTool.Execute(ctx, map[string]any{"path": "note.txt"}); res.IsError {
		t.Fatalf("read_file failed: %s", res.ForLLM)
	}
	readTool.ForgetReads("ledger-forget")
	res := NewWriteFileTool(workspace, true).Execute(ctx, map[string]any{
		"path": "note.txt", "content": "replaced", "overwrite": true,
	})
	if !res.IsError || !strings.Contains(res.ForLLM, "read_before_write") {
		t.Fatalf("overwrite after forgotten reads = %+v, want refusal", res)
	}
}
