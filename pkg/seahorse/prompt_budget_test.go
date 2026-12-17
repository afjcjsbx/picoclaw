package seahorse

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

func TestCompactSeahorseToolDefinitionBudgets(t *testing.T) {
	tools := []struct {
		name string
		tool promptDefinitionTool
		max  int
	}{
		{"short_grep", NewGrepTool(nil), 2350},
		{"short_expand", NewExpandTool(nil), 1400},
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
	t.Logf("seahorse total = %d chars", total)
	if total > 3700 {
		t.Errorf("seahorse tool definitions total %d chars, want <= %d", total, 3700)
	}
}
