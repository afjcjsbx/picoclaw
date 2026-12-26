package fstools

import (
	"strings"
	"testing"
)

func TestFileToolDescriptionsSteerAwayFromShellEquivalents(t *testing.T) {
	readTool := NewReadFileTool(t.TempDir(), true, MaxReadFileSize)
	if !strings.Contains(readTool.Description(), "instead of cat/head/tail/ls") {
		t.Fatalf("read_file description missing shell alternative guidance: %s", readTool.Description())
	}

	writeTool := NewWriteFileTool(t.TempDir(), true)
	if !strings.Contains(writeTool.Description(), "instead of echo/cat heredoc") {
		t.Fatalf("write_file description missing heredoc guidance: %s", writeTool.Description())
	}

	editTool := NewEditFileTool(t.TempDir(), true)
	if !strings.Contains(editTool.Description(), "instead of sed/awk") {
		t.Fatalf("edit_file description missing sed/awk guidance: %s", editTool.Description())
	}

	searchTool := NewSearchFilesTool(t.TempDir(), true)
	if !strings.Contains(searchTool.Description(), "instead of piping grep through head/tail or sed") {
		t.Fatalf("search_files description missing grep/head guidance: %s", searchTool.Description())
	}
}
