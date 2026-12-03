package agent

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sipeed/picoclaw/pkg/providers"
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

func TestToolBatchEnforceTurnBudgetKeepsArtifactReadInline(t *testing.T) {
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
	artifactArgs := map[string]any{"path": ".artifacts/tool/exec_1.txt"}
	pcs := []*preparedCall{
		{name: "read_file", kind: preparedRun, args: artifactArgs, result: &tools.ToolResult{ForLLM: page}},
		{
			name: "read_file", kind: preparedRun,
			args:   map[string]any{"path": "notes.txt"},
			result: &tools.ToolResult{ForLLM: page},
		},
	}

	b.enforceTurnBudget(pcs)

	if pcs[0].result.LargeResultSpilled {
		t.Fatal("a read_file page of an artifact must stay inline")
	}
	if !pcs[1].result.LargeResultSpilled {
		t.Fatal("a read_file page of a regular file should still be forced to a preview")
	}
}

func TestReadsSpillArtifact(t *testing.T) {
	ws := t.TempDir()
	tests := []struct {
		name string
		tool string
		path string
		want bool
	}{
		{"relative artifact", "read_file", ".artifacts/tool/a.txt", true},
		{"absolute artifact", "read_file", ws + "/.artifacts/mcp/a.txt", true},
		// Exec spills under its own working directory, not the workspace.
		{"exec working directory artifact", "read_file", "/srv/project/.artifacts/tool/exec_1.txt", true},
		{"regular file", "read_file", "notes.txt", false},
		{"escape via dotdot", "read_file", ".artifacts/../notes.txt", false},
		{"sibling prefix", "read_file", ".artifacts-old/a.txt", false},
		{"other tool", "exec", ".artifacts/tool/a.txt", false},
		{"no path", "read_file", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := readsSpillArtifact(tt.tool, map[string]any{"path": tt.path})
			if got != tt.want {
				t.Fatalf("readsSpillArtifact(%q, %q) = %v, want %v", tt.tool, tt.path, got, tt.want)
			}
		})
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
			result := &tools.ToolResult{ForLLM: strings.Repeat("b", 8*1024)}

			b.spillForTurnBudgetIfNeeded(result, "exec", nil)

			if result.LargeResultSpilled != tt.wantSpill {
				t.Fatalf("spilled = %v, want %v", result.LargeResultSpilled, tt.wantSpill)
			}
		})
	}
}
