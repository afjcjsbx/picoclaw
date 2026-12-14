package agent

import (
	"context"
	"testing"

	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

func TestCancelSessionArmsPendingStop(t *testing.T) {
	loop := &AgentLoop{}
	if err := loop.CancelSession("queued-session"); err != nil {
		t.Fatalf("CancelSession() error = %v", err)
	}
	if loop.SessionIdle("queued-session") {
		t.Fatal("session with a pending stop is not idle")
	}
	if !loop.takePendingStop("queued-session") {
		t.Fatal("CancelSession() did not arm a pending stop")
	}
	if !loop.SessionIdle("queued-session") {
		t.Fatal("session is not idle after consuming the pending stop")
	}
}

func TestCancelSessionHandlesPendingPlaceholder(t *testing.T) {
	loop := &AgentLoop{}
	loop.activeTurnStates.Store("pending-session", &turnState{turnID: "pending-test"})
	if err := loop.CancelSession("pending-session"); err != nil {
		t.Fatalf("CancelSession() error = %v", err)
	}
	if !loop.takePendingStop("pending-session") {
		t.Fatal("CancelSession() did not stop a pending placeholder")
	}
}

// movedExecStub records the session keys that /stop asks the exec tool to
// terminate. It intentionally implements only the small killer interface.
type movedExecStub struct {
	killed []string
}

func (t *movedExecStub) Name() string        { return "exec" }
func (t *movedExecStub) Description() string { return "moved exec test stub" }
func (t *movedExecStub) Parameters() map[string]any {
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

func (t *movedExecStub) Execute(context.Context, map[string]any) *toolshared.ToolResult {
	return toolshared.SilentResult("ok")
}

func (t *movedExecStub) KillMovedSessionsForSession(sessionKey string) int {
	t.killed = append(t.killed, sessionKey)
	return 1
}

func TestStopActiveTurnKillsMovedExecSessions(t *testing.T) {
	al, _ := newSystemMessageTestLoop(t)
	stub := &movedExecStub{}
	al.RegisterTool(stub)

	result, err := al.stopActiveTurnForSession("session-stop")
	if err != nil {
		t.Fatalf("stopActiveTurnForSession: %v", err)
	}
	if !result.Stopped {
		t.Fatal("expected /stop to report that the moved command was stopped")
	}
	if len(stub.killed) != 1 || stub.killed[0] != "session-stop" {
		t.Fatalf("killed session keys = %v, want [session-stop]", stub.killed)
	}
}
