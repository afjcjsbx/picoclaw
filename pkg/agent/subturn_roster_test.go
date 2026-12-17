package agent

import (
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/tools"
)

func TestSubagentRosterBlockRunningAndIdle(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()

	root := &turnState{
		turnID:       "main-turn-1",
		sessionKey:   "session-1",
		agentID:      "main",
		childTurnIDs: []string{"subturn-live"},
	}
	child := &turnState{
		turnID:          "main-turn-2",
		childID:         "subturn-live",
		sessionKey:      "subturn-live",
		agentID:         "helper",
		depth:           1,
		parentTurnID:    "main-turn-1",
		parentTurnState: root,
		goal:            "live research",
		startedAt:       time.Now().Add(-10 * time.Second),
	}
	al.activeTurnStates.Store(root.sessionKey, root)
	al.activeTurnStates.Store(child.childID, child)
	defer al.activeTurnStates.Delete(root.sessionKey)
	defer al.activeTurnStates.Delete(child.childID)

	al.recentSubTurns.remember("session-1", &recentSubTurn{
		childID:       "subturn-idle",
		agentID:       "main",
		status:        tools.SubTurnStatusCompleted,
		resultSummary: "finished result",
		finishedAt:    time.Now(),
	})

	block := al.subagentRosterBlock("session-1")
	for _, want := range []string{
		"<subagents>",
		"subturn-live (helper, running): live research",
		"subturn-idle (main, idle): finished result",
		"</subagents>",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("roster missing %q:\n%s", want, block)
		}
	}
	if strings.Index(block, "subturn-live") > strings.Index(block, "subturn-idle") {
		t.Errorf("running entry should come first:\n%s", block)
	}
}

func TestSubagentRosterOnlyCompactedSummary(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()

	if got := al.augmentSummaryWithSubagents("session-1", ""); got != "" {
		t.Fatalf("empty summary should stay empty, got %q", got)
	}
	if got := al.augmentSummaryWithSubagents("session-1", "  summary  "); got != "summary" {
		t.Fatalf("summary without children = %q", got)
	}

	al.recentSubTurns.remember("session-1", &recentSubTurn{
		childID:    "subturn-1",
		status:     tools.SubTurnStatusCompleted,
		goal:       "task",
		finishedAt: time.Now(),
	})
	got := al.augmentSummaryWithSubagents("session-1", "summary")
	if !strings.HasPrefix(got, "summary\n\n<subagents>") {
		t.Fatalf("augmented summary = %q", got)
	}
	if again := al.augmentSummaryWithSubagents("session-1", got); strings.Count(again, "<subagents>") != 1 {
		t.Fatalf("roster block duplicated: %q", again)
	}
}

func TestSubagentRosterBounded(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()

	for i := 0; i < subagentRosterMaxEntries+5; i++ {
		al.recentSubTurns.remember("session-1", &recentSubTurn{
			childID:    "subturn-" + string(rune('a'+i)),
			agentID:    "main",
			status:     tools.SubTurnStatusCompleted,
			goal:       "task",
			finishedAt: time.Now().Add(time.Duration(i) * time.Second),
		})
	}
	block := al.subagentRosterBlock("session-1")
	if got := strings.Count(block, "\n- "); got > subagentRosterMaxEntries {
		t.Fatalf("roster entries = %d, want <= %d", got, subagentRosterMaxEntries)
	}
}
