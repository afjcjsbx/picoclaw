package agent

import (
	"testing"
	"time"
)

func TestCollectOutstandingWorkDescendant(t *testing.T) {
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	defer cleanup()

	root := &turnState{
		turnID:       "main-turn-1",
		childID:      "child-root",
		sessionKey:   "child-root",
		depth:        0,
		childTurnIDs: []string{"subturn-2"},
	}
	grandchild := &turnState{
		turnID:          "main-turn-2",
		childID:         "subturn-2",
		sessionKey:      "subturn-2",
		agentID:         "helper",
		depth:           1,
		parentTurnID:    "main-turn-1",
		parentTurnState: root,
		goal:            "watch the logs",
		startedAt:       time.Now(),
	}
	al.activeTurnStates.Store(root.sessionKey, root)
	al.activeTurnStates.Store(grandchild.childID, grandchild)
	defer al.activeTurnStates.Delete(root.sessionKey)
	defer al.activeTurnStates.Delete(grandchild.childID)

	out := al.collectOutstandingWork("child-root")
	if len(out) != 1 {
		t.Fatalf("outstanding = %+v, want one descendant", out)
	}
	if out[0].Kind != "subagent" || out[0].ID != "subturn-2" {
		t.Fatalf("outstanding entry = %+v", out[0])
	}
	if out[0].Detail != "helper, running: watch the logs" {
		t.Fatalf("detail = %q", out[0].Detail)
	}
}
