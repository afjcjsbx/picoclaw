package fstools

import (
	"encoding/json"
	"testing"
)

type promptDefinitionTool interface {
	Name() string
	Description() string
	Parameters() map[string]any
}

func promptDefinitionChars(t *testing.T, tool promptDefinitionTool) int {
	t.Helper()
	payload, err := json.Marshal(struct {
		Name        string         `json:"name"`
		Description string         `json:"description"`
		Parameters  map[string]any `json:"parameters"`
	}{tool.Name(), tool.Description(), tool.Parameters()})
	if err != nil {
		t.Fatalf("marshal %s definition: %v", tool.Name(), err)
	}
	return len(payload)
}

func TestCompactFileToolDefinitionBudgets(t *testing.T) {
	tmpDir := t.TempDir()
	tools := []struct {
		name string
		tool promptDefinitionTool
		max  int
	}{
		{"edit_file", NewEditFileTool(tmpDir, false), 1450},
		{"append_file", NewAppendFileTool(tmpDir, false), 450},
		{"write_file", NewWriteFileTool(tmpDir, false), 1200},
		{
			"read_file",
			NewReadFileAutoTool(tmpDir, false, MaxReadFileSize, DefaultReadFileMaxLines, DefaultReadFileMaxLineLength),
			1150,
		},
		{"search_files", NewSearchFilesTool(tmpDir, false), 2000},
	}
	total := 0
	for _, tt := range tools {
		got := promptDefinitionChars(t, tt.tool)
		t.Logf("%s = %d chars", tt.name, got)
		total += got
		if got > tt.max {
			t.Errorf("%s tool definition is %d chars, want <= %d", tt.name, got, tt.max)
		}
	}
	t.Logf("fs total = %d chars", total)
	if total > 6200 {
		t.Errorf("file tool definitions total %d chars, want <= %d", total, 6200)
	}
}
