package agent

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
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
			result: &toolshared.ToolResult{ForLLM: strings.Repeat("a", 10*1024)},
		},
		{
			name:   "second",
			kind:   preparedRun,
			result: &toolshared.ToolResult{ForLLM: strings.Repeat("b", 10*1024)},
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

func TestToolBatchEnforceTurnBudgetKeepsSelfPagedResultsInline(t *testing.T) {
	workspace := t.TempDir()
	reg := tools.NewToolRegistry()
	reg.SetWorkspace(workspace)
	reg.SetMaxInlineResultRunes(64 * 1024)

	ts := &turnState{agent: &AgentInstance{
		Tools:     reg,
		Workspace: workspace,
	}}
	b := &toolBatch{
		ts: ts,
		exec: &turnExecution{
			toolResultBudgetRunes: 64 * 1024,
			toolTurnBudgetRunes:   16 * 1024,
		},
	}
	page := strings.Repeat("a", 12*1024)
	pcs := []*preparedCall{
		{name: "read_file", kind: preparedRun, result: &toolshared.ToolResult{ForLLM: page, SelfPaged: true}},
		{name: "search_files", kind: preparedRun, result: &toolshared.ToolResult{ForLLM: page, SelfPaged: true}},
		// A hook-built result under the same name is not self-paged and must
		// still be bounded by the aggregate budget.
		{name: "read_file", kind: preparedRun, result: &toolshared.ToolResult{ForLLM: page}},
	}

	b.enforceTurnBudget(pcs)

	if pcs[0].result.LargeResultSpilled {
		t.Fatal("a read_file page must stay inline")
	}
	if pcs[1].result.LargeResultSpilled {
		t.Fatal("a search_files page must stay inline")
	}
	if !pcs[2].result.LargeResultSpilled {
		t.Fatal("an unmarked read_file result should still be forced to a preview")
	}
}

func TestToolBatchTurnBudgetMeasuresLiveToolResults(t *testing.T) {
	big := strings.Repeat("a", 10*1024)
	evicted := "[Old tool output archived at /w/.artifacts/evicted/tool_result_1.txt; read_file it, or re-run the tool]"
	tests := []struct {
		name      string
		messages  []providers.Message
		turnStart int
		wantSpill bool
	}{
		{
			name: "earlier results of the turn still in context",
			messages: []providers.Message{
				{Role: "user", Content: "go"},
				{Role: "tool", Content: big},
			},
			wantSpill: true,
		},
		{
			name: "earlier results evicted from context",
			messages: []providers.Message{
				{Role: "user", Content: "go"},
				{Role: "tool", Content: evicted},
			},
		},
		{
			name: "results from before the turn do not count",
			messages: []providers.Message{
				{Role: "tool", Content: big},
				{Role: "user", Content: "go"},
			},
			turnStart: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := tools.NewToolRegistry()
			reg.SetWorkspace(t.TempDir())
			reg.SetMaxInlineResultRunes(64 * 1024)
			b := &toolBatch{
				ts:       &turnState{agent: &AgentInstance{Tools: reg}},
				messages: tt.messages,
				exec: &turnExecution{
					currentTurnStart:      tt.turnStart,
					toolResultBudgetRunes: 64 * 1024,
					toolTurnBudgetRunes:   16 * 1024,
				},
			}
			result := &toolshared.ToolResult{ForLLM: strings.Repeat("b", 8*1024)}

			b.spillForTurnBudgetIfNeeded(result, "exec")

			if result.LargeResultSpilled != tt.wantSpill {
				t.Fatalf("spilled = %v, want %v", result.LargeResultSpilled, tt.wantSpill)
			}
		})
	}
}

// The budget is in runes. The byte count is only a cheap upper bound used to
// skip the rune count: multi-byte text that is over the budget in bytes but well
// under it in runes must not be spilled.
func TestToolBatchTurnBudgetCountsRunesNotBytes(t *testing.T) {
	const budget = 16 * 1024
	tests := []struct {
		name      string
		content   string
		wantSpill bool
	}{
		{"ascii under budget", strings.Repeat("a", 10*1024), false},
		{"ascii over budget", strings.Repeat("a", budget+1), true},
		{"multibyte over budget in bytes only", strings.Repeat("字", 7*1024), false}, // 21 KiB, 7168 runes
		{"multibyte over budget in runes", strings.Repeat("字", budget+1), true},
		{"below the spill minimum", strings.Repeat("a", turnBudgetSpillMinRunes), false},
	}
	for _, tt := range tests {
		newBatch := func() *toolBatch {
			reg := tools.NewToolRegistry()
			reg.SetWorkspace(t.TempDir())
			reg.SetMaxInlineResultRunes(64 * 1024)
			return &toolBatch{
				ts:   &turnState{agent: &AgentInstance{Tools: reg}},
				exec: &turnExecution{toolResultBudgetRunes: 64 * 1024, toolTurnBudgetRunes: budget},
			}
		}
		t.Run("sequential "+tt.name, func(t *testing.T) {
			result := &toolshared.ToolResult{ForLLM: tt.content}
			newBatch().spillForTurnBudgetIfNeeded(result, "exec")
			if result.LargeResultSpilled != tt.wantSpill {
				t.Fatalf("spilled = %v, want %v", result.LargeResultSpilled, tt.wantSpill)
			}
		})
		t.Run("batch "+tt.name, func(t *testing.T) {
			pc := &preparedCall{name: "exec", kind: preparedRun, result: &toolshared.ToolResult{ForLLM: tt.content}}
			newBatch().enforceTurnBudget([]*preparedCall{pc})
			if pc.result.LargeResultSpilled != tt.wantSpill {
				t.Fatalf("spilled = %v, want %v", pc.result.LargeResultSpilled, tt.wantSpill)
			}
		})
	}
}
