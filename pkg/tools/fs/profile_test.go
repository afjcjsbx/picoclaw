package fstools

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestReadFilePortableProfile(t *testing.T) {
	root := t.TempDir()
	tool := NewReadFileAutoTool(root, true, 1024, 10, 100)
	profile, ok := tool.PortableToolProfile(map[string]any{"path": "notes.txt"})
	if !ok || profile.Name != toolshared.ProfileFileRead {
		t.Fatalf("profile = %+v ok=%v", profile, ok)
	}
	if got := profile.Input["path"]; got != filepath.Join(root, "notes.txt") {
		t.Fatalf("path = %v", got)
	}
	result, ok := tool.PortableToolProfileResult(
		map[string]any{"path": "notes.txt"},
		&toolshared.ToolResult{ForLLM: "content"},
	)
	if !ok || result.Result["content"] == nil {
		t.Fatalf("result = %+v ok=%v", result, ok)
	}
	content, _ := result.Result["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("content = %+v", result.Result["content"])
	}
	block, _ := content[0].(map[string]any)
	if block["type"] != "text" || block["text"] != "content" {
		t.Fatalf("block = %+v", block)
	}
	failed, ok := tool.PortableToolProfileResult(
		map[string]any{"path": "notes.txt"},
		&toolshared.ToolResult{ForLLM: "missing", IsError: true},
	)
	if !ok || failed.Result["error"] != "missing" {
		t.Fatalf("failed = %+v", failed)
	}
}

func TestReadFilePortableBinaryProfile(t *testing.T) {
	root := t.TempDir()
	payload := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x00}
	if err := os.WriteFile(filepath.Join(root, "blob.bin"), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	tool := NewReadFileAutoTool(root, true, 1024, 10, 100)
	args := map[string]any{"path": "blob.bin", "offset": 0, "length": 12}
	result := tool.Execute(toolshared.WithPortableProfileCapture(context.Background()), args)
	if result.IsError {
		t.Fatalf("read failed: %s", result.ForLLM)
	}
	profile, ok := tool.PortableToolProfileResult(args, result)
	if !ok {
		t.Fatal("missing file.read profile")
	}
	content, _ := profile.Result["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("content = %+v", profile.Result["content"])
	}
	block, _ := content[0].(map[string]any)
	if block["type"] != "binary" || block["media_type"] != "image/png" {
		t.Fatalf("binary block = %+v", block)
	}
	encoded, _ := block["data"].(string)
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if string(decoded) != string(payload) {
		t.Fatalf("decoded = %v, want %v", decoded, payload)
	}
}

func TestFileModifyPortableProfile(t *testing.T) {
	root := t.TempDir()
	write := NewWriteFileTool(root, true)
	profile, ok := write.PortableToolProfile(map[string]any{"path": "new.txt", "content": "x"})
	if !ok || profile.Name != toolshared.ProfileFileModify {
		t.Fatalf("write profile = %+v ok=%v", profile, ok)
	}
	operations, _ := profile.Input["operations"].([]any)
	op, _ := operations[0].(map[string]any)
	if op["kind"] != "write" || op["path"] != filepath.Join(root, "new.txt") {
		t.Fatalf("operations = %+v", profile.Input["operations"])
	}
	result, ok := write.PortableToolProfileResult(
		map[string]any{"path": "new.txt", "content": "x"},
		&toolshared.ToolResult{ForLLM: "ok"},
	)
	if !ok || len(result.Result) != 0 {
		t.Fatalf("result = %+v ok=%v", result, ok)
	}

	edit := NewEditFileTool(root, true)
	profile, ok = edit.PortableToolProfile(map[string]any{"path": "old.txt", "old_text": "a", "new_text": "b"})
	operations, _ = profile.Input["operations"].([]any)
	op, _ = operations[0].(map[string]any)
	if !ok || op["kind"] != "edit" {
		t.Fatalf("edit profile = %+v ok=%v", profile, ok)
	}
	deleteTool := NewDeleteFileTool(root, true)
	profile, ok = deleteTool.PortableToolProfile(map[string]any{"path": "old.txt"})
	operations, _ = profile.Input["operations"].([]any)
	op, _ = operations[0].(map[string]any)
	if !ok || op["kind"] != "delete" {
		t.Fatalf("delete profile = %+v ok=%v", profile, ok)
	}
}
