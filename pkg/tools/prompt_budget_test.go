package tools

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

// TestCompactCoreToolDefinitionBudgets guards the token-saving goal of the
// compact tool prompt refactor: growing a description or schema past its
// budget should require updating this test deliberately.
func TestCompactCoreToolDefinitionBudgets(t *testing.T) {
	tools := []struct {
		name string
		tool promptDefinitionTool
		max  int
	}{
		{"exec", &ExecTool{foregroundCap: maxForegroundTimeout}, 3600},
		{"todo", NewTodoTool(), 2600},
		{"memory", NewMemoryTool(t.TempDir(), 60, 40), 1350},
		{"spawn", NewSpawnTool(), 2100},
		{"cron", &CronTool{}, 2350},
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
	t.Logf("core total = %d chars", total)
	if total > 12000 {
		t.Errorf("core tool definitions total %d chars, want <= %d", total, 12000)
	}
}
