package agent

import (
	"context"
	"testing"

	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
)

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

	result, err := al.stopActiveTurnForOrigin("session-stop", nil)
	if err != nil {
		t.Fatalf("stopActiveTurnForOrigin: %v", err)
	}
	if !result.Stopped {
		t.Fatal("expected /stop to report that the moved command was stopped")
	}
	if len(stub.killed) != 1 || stub.killed[0] != "session-stop" {
		t.Fatalf("killed session keys = %v, want [session-stop]", stub.killed)
	}
}
