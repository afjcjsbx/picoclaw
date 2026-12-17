package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/tools"
)

func newControlFixture(t *testing.T) (*AgentLoop, *turnState, *turnState) {
	t.Helper()
	al, _, _, _, cleanup := newTestAgentLoop(t) //nolint:dogsled
	t.Cleanup(cleanup)

	root := &turnState{
		ctx:          context.Background(),
		turnID:       "main-turn-1",
		sessionKey:   "session-1",
		agentID:      "main",
		depth:        0,
		childTurnIDs: []string{"subturn-1"},
	}
	child := &turnState{
		ctx:             context.Background(),
		turnID:          "main-turn-2",
		childID:         "subturn-1",
		sessionKey:      "subturn-1",
		agentID:         "main",
		depth:           1,
		parentTurnID:    "main-turn-1",
		parentTurnState: root,
		session:         newEphemeralSession(),
		al:              al,
	}
	al.activeTurnStates.Store(root.sessionKey, root)
	al.activeTurnStates.Store(child.childID, child)
	t.Cleanup(func() {
		al.activeTurnStates.Delete(root.sessionKey)
		al.activeTurnStates.Delete(child.childID)
	})
	return al, root, child
}

func TestSubagentControllerStop(t *testing.T) {
	al, _, child := newControlFixture(t)
	controller := newSubagentController(al)

	if err := controller.StopSubagent("session-1", "subturn-1"); err != nil {
		t.Fatalf("StopSubagent: %v", err)
	}
	if !child.isFinished.Load() {
		t.Fatal("child should be finished after stop")
	}
	if !child.hardAbortRequested() {
		t.Fatal("child should be hard-aborted")
	}
}

func TestSubagentControllerSteer(t *testing.T) {
	al, _, _ := newControlFixture(t)
	controller := newSubagentController(al)

	if err := controller.SteerSubagent("session-1", "subturn-1", "focus on pricing"); err != nil {
		t.Fatalf("SteerSubagent: %v", err)
	}
	if got := al.pendingSteeringCountForScope("subturn-1"); got != 1 {
		t.Fatalf("pending steering = %d, want 1", got)
	}
	messages := al.dequeueSteeringMessagesForScope("subturn-1")
	if len(messages) != 1 || !strings.Contains(messages[0].Content, "focus on pricing") {
		t.Fatalf("steering messages = %+v", messages)
	}
}

func TestSubagentControllerRejectsForeignSession(t *testing.T) {
	al, _, _ := newControlFixture(t)
	controller := newSubagentController(al)

	if err := controller.StopSubagent("other-session", "subturn-1"); err == nil {
		t.Fatal("expected not-found error for another session")
	}
	if err := controller.SteerSubagent("other-session", "subturn-1", "hello"); err == nil {
		t.Fatal("expected not-found error for another session")
	}
}

func TestSubagentControllerRejectsRoot(t *testing.T) {
	al, _, _ := newControlFixture(t)
	controller := newSubagentController(al)

	if err := controller.StopSubagent("session-1", "main-turn-1"); err == nil {
		t.Fatal("root turn must not be stoppable through the subagent controller")
	}
}

func TestSubagentControllerNotFound(t *testing.T) {
	al, _, _ := newControlFixture(t)
	controller := newSubagentController(al)

	err := controller.StopSubagent("session-1", "subturn-404")
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("error = %v, want not found", err)
	}
}

var _ tools.SubagentController = (*subagentController)(nil)
