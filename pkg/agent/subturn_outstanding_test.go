package agent

import (
	"testing"
	"time"
)

// newOutstandingFixture registers a child turn and a still-running grandchild,
// mirroring the production shape: the grandchild keeps a parent pointer to the
// child, and every turn is keyed in activeTurnStates by its own handle.
func newOutstandingFixture(t *testing.T) (*AgentLoop, *turnState, *turnState) {
	t.Helper()

	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	t.Cleanup(cleanup)

	child := &turnState{
		turnID:     "main-turn-2",
		childID:    "subturn-1",
		sessionKey: "subturn-1",
		agentID:    "main",
		depth:      1,
		goal:       "parent child",
	}
	grandchild := &turnState{
		turnID:          "main-turn-3",
		childID:         "subturn-2",
		sessionKey:      "subturn-2",
		agentID:         "helper",
		depth:           2,
		parentTurnID:    "main-turn-2",
		parentTurnState: child,
		goal:            "watch the logs",
		startedAt:       time.Now(),
	}

	al.activeTurnStates.Store(child.childID, child)
	al.activeTurnStates.Store(grandchild.childID, grandchild)
	t.Cleanup(func() {
		al.activeTurnStates.Delete(child.childID)
		al.activeTurnStates.Delete(grandchild.childID)
	})
	return al, child, grandchild
}

// TestCollectOutstandingWorkDescendantAfterChildTurnEnd reproduces the real
// lifecycle: runTurn clears the child's own active-turn entry before
// spawnSubTurn collects outstanding work. The running grandchild must still be
// reported through its parent pointer.
func TestCollectOutstandingWorkDescendantAfterChildTurnEnd(t *testing.T) {
	al, child, _ := newOutstandingFixture(t)

	// This is what runTurn's deferred cleanup does when the child answers.
	al.clearActiveTurn(child)

	out := al.collectOutstandingWork("subturn-1")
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

// TestCollectOutstandingWorkSkipsSelf ensures a child that is still registered
// never reports itself as its own outstanding descendant.
func TestCollectOutstandingWorkSkipsSelf(t *testing.T) {
	al, _, _ := newOutstandingFixture(t)

	out := al.collectOutstandingWork("subturn-1")
	if len(out) != 1 || out[0].ID != "subturn-2" {
		t.Fatalf("outstanding = %+v, want only subturn-2", out)
	}
}

// TestCollectOutstandingWorkSkipsFinishedDescendant ensures a descendant that
// already finished (but is still waiting to be removed from the registry) is
// not reported as outstanding.
func TestCollectOutstandingWorkSkipsFinishedDescendant(t *testing.T) {
	al, child, grandchild := newOutstandingFixture(t)
	al.clearActiveTurn(child)
	grandchild.isFinished.Store(true)

	if out := al.collectOutstandingWork("subturn-1"); len(out) != 0 {
		t.Fatalf("outstanding = %+v, want none", out)
	}
}

// TestCollectOutstandingWorkDeepDescendants checks that ancestry is walked past
// the direct child and that the result is ordered by start time.
func TestCollectOutstandingWorkDeepDescendants(t *testing.T) {
	al, child, grandchild := newOutstandingFixture(t)
	al.clearActiveTurn(child)

	great := &turnState{
		turnID:          "main-turn-4",
		childID:         "subturn-3",
		sessionKey:      "subturn-3",
		agentID:         "helper",
		depth:           3,
		parentTurnID:    "main-turn-3",
		parentTurnState: grandchild,
		goal:            "compile the report",
		startedAt:       grandchild.startedAt.Add(time.Second),
	}
	al.activeTurnStates.Store(great.childID, great)
	t.Cleanup(func() { al.activeTurnStates.Delete(great.childID) })

	out := al.collectOutstandingWork("subturn-1")
	if len(out) != 2 {
		t.Fatalf("outstanding = %+v, want two descendants", out)
	}
	if out[0].ID != "subturn-2" || out[1].ID != "subturn-3" {
		t.Fatalf("outstanding order = %+v, want subturn-2 then subturn-3", out)
	}
}

// TestCollectOutstandingWorkIgnoresUnrelatedTurns ensures ancestry filtering
// does not leak subagents from another conversation tree.
func TestCollectOutstandingWorkIgnoresUnrelatedTurns(t *testing.T) {
	al, _, _ := newOutstandingFixture(t)
	unrelated := &turnState{
		turnID:     "main-turn-other",
		childID:    "subturn-other",
		sessionKey: "subturn-other",
		agentID:    "helper",
		depth:      1,
		goal:       "other conversation",
		startedAt:  time.Now(),
	}
	al.activeTurnStates.Store(unrelated.childID, unrelated)
	t.Cleanup(func() { al.activeTurnStates.Delete(unrelated.childID) })

	out := al.collectOutstandingWork("subturn-1")
	if len(out) != 1 || out[0].ID != "subturn-2" {
		t.Fatalf("outstanding = %+v, want only subturn-2", out)
	}
}
