package agent

import (
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/tools"
)

func TestSubagentStatusProviderListsLiveChildren(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()

	started := time.Now().Add(-time.Minute)
	root := &turnState{
		turnID:       "main-turn-1",
		sessionKey:   "session-1",
		depth:        0,
		agentID:      "main",
		childTurnIDs: []string{"subturn-1"},
	}
	child := &turnState{
		turnID:          "main-turn-2",
		childID:         "subturn-1",
		label:           "report",
		sessionKey:      "subturn-1",
		depth:           1,
		agentID:         "main",
		parentTurnID:    "main-turn-1",
		parentTurnState: root,
		phase:           TurnPhaseTools,
		goal:            "inspect the logs",
		userMessage:     "Context:\nthe parent is auditing\n\nGoal:\ninspect the logs",
		startedAt:       started,
	}
	al.activeTurnStates.Store(root.sessionKey, root)
	al.activeTurnStates.Store("subturn-1", child)
	defer al.activeTurnStates.Delete(root.sessionKey)
	defer al.activeTurnStates.Delete("subturn-1")

	provider := newSubagentStatusProvider(al)
	got := provider.ListSubagents("session-1")
	if len(got) != 1 {
		t.Fatalf("ListSubagents() returned %d entries, want 1", len(got))
	}
	entry := got[0]
	if entry.ID != "subturn-1" {
		t.Errorf("ID = %q, want subturn-1", entry.ID)
	}
	if entry.Label != "report" {
		t.Errorf("Label = %q, want report", entry.Label)
	}
	if entry.ParentID != "main-turn-1" {
		t.Errorf("ParentID = %q, want main-turn-1", entry.ParentID)
	}
	if entry.Task != "inspect the logs" {
		t.Errorf("Task = %q, want the task line without the prompt scaffold", entry.Task)
	}
	if entry.Phase != string(TurnPhaseTools) {
		t.Errorf("Phase = %q, want tools", entry.Phase)
	}
	if entry.Depth != 1 {
		t.Errorf("Depth = %d, want 1", entry.Depth)
	}
	if !entry.StartedAt.Equal(started) {
		t.Errorf("StartedAt = %v, want %v", entry.StartedAt, started)
	}
}

func TestSubagentStatusProviderSkipsRootAndOtherSessions(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()

	root := &turnState{
		turnID:     "main-turn-1",
		sessionKey: "session-1",
		agentID:    "main",
	}
	al.activeTurnStates.Store(root.sessionKey, root)
	defer al.activeTurnStates.Delete(root.sessionKey)

	provider := newSubagentStatusProvider(al)
	if got := provider.ListSubagents("session-1"); len(got) != 0 {
		t.Errorf("root turn must not be reported as a subagent, got %+v", got)
	}
	if got := provider.ListSubagents("other-session"); len(got) != 0 {
		t.Errorf("other sessions must stay invisible, got %+v", got)
	}
	if got := provider.ListSubagents(""); len(got) != 0 {
		t.Errorf("empty session key must not list every session, got %+v", got)
	}
}

func TestSubagentTaskFromPrompt(t *testing.T) {
	tests := []struct {
		name   string
		prompt string
		want   string
	}{
		{
			name:   "goal prompt",
			prompt: "Context:\nthe parent is auditing\n\nGoal:\nwrite the report",
			want:   "write the report",
		},
		{
			name:   "legacy task prompt",
			prompt: "You are a spawned subagent labeled \"x\". Complete the task.\n\nTask: write the report",
			want:   "write the report",
		},
		{
			name:   "delegated raw task",
			prompt: "summarize the logs",
			want:   "summarize the logs",
		},
		{
			name:   "empty",
			prompt: "   ",
			want:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := subagentTaskFromPrompt(tt.prompt); got != tt.want {
				t.Errorf("subagentTaskFromPrompt() = %q, want %q", got, tt.want)
			}
		})
	}
}

var _ tools.SubagentStatusProvider = (*subagentStatusProvider)(nil)
