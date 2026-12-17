package fstools

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func trashEntries(t *testing.T, workspace string) []string {
	t.Helper()
	dir := filepath.Join(workspace, trashDirName)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	var ids []string
	for _, entry := range entries {
		if entry.IsDir() || strings.HasSuffix(entry.Name(), ".path") {
			continue
		}
		ids = append(ids, entry.Name())
	}
	return ids
}

func trashedEntryFor(t *testing.T, workspace, original string) string {
	t.Helper()
	dir := filepath.Join(workspace, trashDirName)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read trash: %v", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".path") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(data)) != original {
			continue
		}
		id := strings.TrimSuffix(name, ".path")
		if _, err := os.Stat(filepath.Join(dir, id)); err != nil {
			t.Fatalf("missing trashed file for %s: %v", original, err)
		}
		return id
	}
	t.Fatalf("no trash entry for %s", original)
	return ""
}

func assertTrashedContent(t *testing.T, workspace, original, want string) string {
	t.Helper()
	id := trashedEntryFor(t, workspace, original)
	data, err := os.ReadFile(filepath.Join(workspace, trashDirName, id))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != want {
		t.Fatalf("trashed content = %q, want %q", data, want)
	}
	return id
}

func TestDeleteFileTool_MovesRegularFileToTrash(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "nested", "note.txt")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("temporary"), 0o600); err != nil {
		t.Fatal(err)
	}

	tool := NewDeleteFileTool(workspace, true)
	result := tool.Execute(context.Background(), map[string]any{"path": "nested/note.txt"})
	if result.IsError {
		t.Fatalf("delete failed: %s", result.ForLLM)
	}
	if !result.Silent {
		t.Fatal("delete_file result should be silent")
	}
	if !strings.Contains(result.ForLLM, filepath.Join(workspace, "nested", "note.txt")) {
		t.Fatalf("result should name the deleted path: %q", result.ForLLM)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("source file still exists after delete: %v", err)
	}
	assertTrashedContent(t, workspace, path, "temporary")
}

func TestDeleteFileTool_RejectsBadInputs(t *testing.T) {
	workspace := t.TempDir()
	tool := NewDeleteFileTool(workspace, true)

	for name, args := range map[string]map[string]any{
		"missing path": {},
		"blank path":   {"path": "   "},
		"non-string":   {"path": 42},
	} {
		result := tool.Execute(context.Background(), args)
		if !result.IsError || !strings.Contains(result.ForLLM, "path is required") {
			t.Errorf("%s: got %+v, want path is required error", name, result)
		}
	}

	result := tool.Execute(context.Background(), map[string]any{"path": "missing.txt"})
	if !result.IsError || !strings.Contains(result.ForLLM, "file not found") {
		t.Fatalf("missing file: got %+v, want file not found error", result)
	}
}

func TestDeleteFileTool_RefusesDirectoriesSymlinksAndSpecialFiles(t *testing.T) {
	workspace := t.TempDir()
	if err := os.Mkdir(filepath.Join(workspace, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(workspace, "full"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "full", "keep.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(workspace, "target.txt")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(workspace, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Logf("symlinks unavailable: %v", err)
	}

	tool := NewDeleteFileTool(workspace, true)
	for _, path := range []string{"empty", "full"} {
		result := tool.Execute(context.Background(), map[string]any{"path": path})
		if !result.IsError || !strings.Contains(result.ForLLM, "directory") {
			t.Errorf("delete directory %q: got %+v, want directory error", path, result)
		}
		if _, err := os.Stat(filepath.Join(workspace, path)); err != nil {
			t.Errorf("directory %q was removed: %v", path, err)
		}
	}

	if _, err := os.Lstat(link); err == nil {
		result := tool.Execute(context.Background(), map[string]any{"path": "link.txt"})
		if !result.IsError || !strings.Contains(result.ForLLM, "symbolic link") {
			t.Errorf("delete symlink: got %+v, want symbolic link error", result)
		}
		if _, err := os.Lstat(link); err != nil {
			t.Errorf("symlink was removed: %v", err)
		}
		if data, err := os.ReadFile(target); err != nil || string(data) != "keep" {
			t.Errorf("symlink target was affected: %q, %v", data, err)
		}
	}
	if entries := trashEntries(t, workspace); len(entries) != 0 {
		t.Fatalf("refused deletes created trash entries: %v", entries)
	}
}

func TestDeleteFileTool_RefusesFIFO(t *testing.T) {
	workspace := t.TempDir()
	fifo := filepath.Join(workspace, "pipe")
	if err := mkfifoForTest(fifo); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	result := NewDeleteFileTool(workspace, true).Execute(context.Background(), map[string]any{"path": "pipe"})
	if !result.IsError || !strings.Contains(result.ForLLM, "non-regular") {
		t.Fatalf("delete fifo: got %+v, want non-regular error", result)
	}
	if _, err := os.Lstat(fifo); err != nil {
		t.Fatalf("fifo was removed: %v", err)
	}
	if entries := trashEntries(t, workspace); len(entries) != 0 {
		t.Fatalf("refused fifo delete created trash entries: %v", entries)
	}
}

func TestDeleteFileTool_SandboxAndAllowPaths(t *testing.T) {
	workspace := t.TempDir()
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "outside.txt")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	restricted := NewDeleteFileTool(workspace, true)
	result := restricted.Execute(context.Background(), map[string]any{"path": outside})
	if !result.IsError {
		t.Fatalf("delete outside workspace succeeded: %+v", result)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("outside file was removed: %v", err)
	}

	pattern := regexp.MustCompile("^" + regexp.QuoteMeta(outsideDir) + "(?:/|$)")
	allowed := NewDeleteFileTool(workspace, true, []*regexp.Regexp{pattern})
	result = allowed.Execute(context.Background(), map[string]any{"path": outside})
	if result.IsError {
		t.Fatalf("delete via allow_write_paths failed: %s", result.ForLLM)
	}
	if _, err := os.Lstat(outside); !os.IsNotExist(err) {
		t.Fatalf("allowed outside file still exists: %v", err)
	}
	assertTrashedContent(t, workspace, outside, "keep")
}

func TestDeleteFileTool_BlocksProtectedPaths(t *testing.T) {
	workspace := t.TempDir()
	protected := []string{
		filepath.Join(workspace, ".env"),
		filepath.Join(workspace, "sessions", "chat.jsonl"),
	}
	for _, path := range protected {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	tool := NewDeleteFileTool(workspace, true)
	for _, path := range protected {
		result := tool.Execute(context.Background(), map[string]any{"path": path})
		if !result.IsError || !strings.Contains(result.ForLLM, "denied") {
			t.Errorf("delete protected %q: got %+v, want denied error", path, result)
		}
		if _, err := os.Stat(path); err != nil {
			t.Errorf("protected file %q was removed: %v", path, err)
		}
	}

	missing := filepath.Join(workspace, ".ssh", "missing")
	missingResult := tool.Execute(context.Background(), map[string]any{"path": missing})
	if !missingResult.IsError || !strings.Contains(missingResult.ForLLM, "denied") {
		t.Fatalf("delete missing protected path: got %+v, want denied error", missingResult)
	}

	home := t.TempDir()
	t.Setenv("PICOCLAW_HOME", home)
	auth := filepath.Join(home, "auth.json")
	if err := os.WriteFile(auth, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := NewDeleteFileTool(workspace, false).Execute(context.Background(), map[string]any{"path": auth})
	if !result.IsError || !strings.Contains(result.ForLLM, "denied") {
		t.Fatalf("delete auth.json: got %+v, want denied error", result)
	}
	if _, err := os.Stat(auth); err != nil {
		t.Fatalf("auth.json was removed: %v", err)
	}
	if entries := trashEntries(t, workspace); len(entries) != 0 {
		t.Fatalf("protected deletes created trash entries: %v", entries)
	}
}

func TestDeleteFileTool_LeavesMemoryFilesToTheMemoryTool(t *testing.T) {
	workspace := t.TempDir()
	memFile := filepath.Join(workspace, "memory", "MEMORY.md")
	if err := os.MkdirAll(filepath.Dir(memFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(memFile, []byte("fact"), 0o600); err != nil {
		t.Fatal(err)
	}

	tool := NewDeleteFileTool(workspace, true)
	tool.SetMemoryFiles([]string{memFile})
	result := tool.Execute(context.Background(), map[string]any{"path": "memory/MEMORY.md"})
	if !result.IsError || !strings.Contains(result.ForLLM, "memory tool") {
		t.Fatalf("delete memory file: got %+v, want memory tool refusal", result)
	}
	if data, err := os.ReadFile(memFile); err != nil || string(data) != "fact" {
		t.Fatalf("memory file changed: %q, %v", data, err)
	}
	if entries := trashEntries(t, workspace); len(entries) != 0 {
		t.Fatalf("refused memory delete created trash entries: %v", entries)
	}

	unprotected := NewDeleteFileTool(workspace, true)
	result = unprotected.Execute(context.Background(), map[string]any{"path": "memory/MEMORY.md"})
	if result.IsError {
		t.Fatalf("unprotected delete refused: %s", result.ForLLM)
	}
	if _, err := os.Lstat(memFile); !os.IsNotExist(err) {
		t.Fatalf("memory file still exists after delete: %v", err)
	}
	assertTrashedContent(t, workspace, memFile, "fact")
}

func TestDeleteFileTool_RejectsSymlinkedParentOutsideWorkspace(t *testing.T) {
	workspace := t.TempDir()
	outsideDir := t.TempDir()
	outside := filepath.Join(outsideDir, "outside.txt")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(workspace, "escape")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	result := NewDeleteFileTool(workspace, true).Execute(
		context.Background(),
		map[string]any{"path": "escape/outside.txt"},
	)
	if !result.IsError {
		t.Fatalf("delete through escaping symlink succeeded: %+v", result)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("outside file was removed: %v", err)
	}
	if entries := trashEntries(t, workspace); len(entries) != 0 {
		t.Fatalf("escaping delete created trash entries: %v", entries)
	}
}

type testFS interface {
	Execute(ctx context.Context, args map[string]any) *ToolResult
}

func TestDeleteFileTool_ProtectsTrashFromFileTools(t *testing.T) {
	workspace := t.TempDir()
	original := filepath.Join(workspace, "note.txt")
	if err := os.WriteFile(original, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if result := NewDeleteFileTool(workspace, true).Execute(
		context.Background(), map[string]any{"path": "note.txt"},
	); result.IsError {
		t.Fatalf("delete failed: %s", result.ForLLM)
	}
	id := assertTrashedContent(t, workspace, original, "secret")
	trashRel := trashDirName + "/" + id
	trashAbs := filepath.Join(workspace, trashRel)
	allowAll := []*regexp.Regexp{regexp.MustCompile(".*")}

	checks := []struct {
		name string
		tool testFS
		args map[string]any
	}{
		{
			"write_file",
			NewWriteFileTool(workspace, true),
			map[string]any{"path": trashRel, "content": "x", "overwrite": true},
		},
		{
			"write_file allow",
			NewWriteFileTool(workspace, true, allowAll),
			map[string]any{"path": trashAbs, "content": "x", "overwrite": true},
		},
		{
			"edit_file",
			NewEditFileTool(workspace, true),
			map[string]any{"path": trashRel, "old_text": "secret", "new_text": "x"},
		},
		{
			"append_file",
			NewAppendFileTool(workspace, true),
			map[string]any{"path": trashRel, "content": "x"},
		},
		{
			"delete_file",
			NewDeleteFileTool(workspace, true),
			map[string]any{"path": trashRel},
		},
		{
			"read_file",
			NewReadFileTool(workspace, true, MaxReadFileSize),
			map[string]any{"path": trashRel},
		},
	}
	for _, check := range checks {
		result := check.tool.Execute(context.Background(), check.args)
		if !result.IsError || !strings.Contains(result.ForLLM, "denied") {
			t.Errorf("%s on trash: got %+v, want denied error", check.name, result)
		}
	}
	if data, err := os.ReadFile(trashAbs); err != nil || string(data) != "secret" {
		t.Fatalf("trash file was modified: %q, %v", data, err)
	}

	list := NewListDirTool(workspace, true).Execute(context.Background(), map[string]any{"path": "."})
	if list.IsError || strings.Contains(list.ForLLM, trashDirName) {
		t.Fatalf("trash visible in list_dir: %+v", list)
	}
}

func TestDeleteFileTool_WorksWithoutWorkspaceRestriction(t *testing.T) {
	workspace := t.TempDir()
	path := filepath.Join(workspace, "note.txt")
	if err := os.WriteFile(path, []byte("temporary"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := NewDeleteFileTool(workspace, false).Execute(
		context.Background(), map[string]any{"path": path},
	)
	if result.IsError {
		t.Fatalf("delete failed: %s", result.ForLLM)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("source file still exists: %v", err)
	}
	assertTrashedContent(t, workspace, path, "temporary")
}

func TestIsTrashPath(t *testing.T) {
	for _, path := range []string{
		".picoclaw-trash",
		"workspace/.picoclaw-trash/note.txt",
		"workspace/.PICOCLAW-TRASH/note.txt",
		"workspace/.picoclaw*/note.txt",
	} {
		if !IsTrashPath(path) {
			t.Errorf("IsTrashPath(%q) = false, want true", path)
		}
	}
	for _, path := range []string{
		"workspace/note.txt",
		"workspace/.picoclaw-other/note.txt",
		"workspace/*/note.txt",
	} {
		if IsTrashPath(path) {
			t.Errorf("IsTrashPath(%q) = true, want false", path)
		}
	}
}

func TestDeleteFileTool_ParallelSafety(t *testing.T) {
	workspace := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(workspace); err == nil {
		workspace = resolved
	}
	tool := NewDeleteFileTool(workspace, true)
	got := tool.ParallelSafety(map[string]any{"path": "note.txt"})
	if !got.Safe || len(got.Paths) != 1 || !got.Paths[0].Write ||
		got.Paths[0].Path != filepath.Join(workspace, "note.txt") {
		t.Fatalf("delete_file parallel safety = %+v", got)
	}
	if got := tool.ParallelSafety(map[string]any{}); got.Safe {
		t.Fatalf("missing path should be a barrier, got %+v", got)
	}
}
