package agent

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sipeed/picoclaw/pkg/tools"
)

func TestToolBatchEnforceTurnBudgetSpillsLargestFirst(t *testing.T) {
	reg := tools.NewToolRegistry()
	reg.SetWorkspace(t.TempDir())
	reg.SetMaxInlineResultRunes(64 * 1024)

	ts := &turnState{agent: &AgentInstance{
		Tools:               reg,
		ToolTurnBudgetRunes: 16 * 1024,
	}}
	b := &toolBatch{
		ts: ts,
		exec: &turnExecution{
			toolResultBudgetRunes: 64 * 1024,
			toolTurnBudgetRunes:   16 * 1024,
		},
	}
	pcs := []*preparedCall{
		{
			name:   "first",
			kind:   preparedRun,
			result: &tools.ToolResult{ForLLM: strings.Repeat("a", 10*1024)},
		},
		{
			name:   "second",
			kind:   preparedRun,
			result: &tools.ToolResult{ForLLM: strings.Repeat("b", 10*1024)},
		},
	}

	b.enforceTurnBudget(pcs)

	total := 0
	spilled := 0
	for _, pc := range pcs {
		total += utf8.RuneCountInString(pc.result.ContentForLLM())
		if pc.result.LargeResultSpilled {
			spilled++
		}
	}
	if spilled == 0 {
		t.Fatal("expected at least one result to be forced into a preview")
	}
	if total > ts.agent.ToolTurnBudgetRunes {
		t.Fatalf("aggregate tool output = %d runes, want <= %d", total, ts.agent.ToolTurnBudgetRunes)
	}
}
