package tools

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func newStoreManager(t *testing.T, dir string) *SessionManager {
	t.Helper()
	sm := NewSessionManager()
	t.Cleanup(sm.Stop)
	store, err := newSessionStore(dir)
	require.NoError(t, err)
	require.NoError(t, sm.UseStore(store))
	return sm
}

func seedRunningSession(t *testing.T, dir, id, output string) (*SessionManager, *ProcessSession) {
	t.Helper()
	sm := newStoreManager(t, dir)
	session := &ProcessSession{
		ID:        id,
		Command:   "sleep 30",
		StartTime: time.Now().Unix(),
		Status:    "running",
	}
	sm.AttachStore(session)
	sm.Add(session)
	session.appendOutput([]byte(output))
	// Close the log handle without completing the session: this is the state
	// left behind when the gateway exits while the command is still running.
	session.closeSpill()
	return sm, session
}

func TestSessionManagerRestoresCompletedSession(t *testing.T) {
	dir := t.TempDir()
	sm := newStoreManager(t, dir)

	session := &ProcessSession{ID: "done1234", Command: "echo hello", StartTime: 100, Status: "running"}
	sm.AttachStore(session)
	sm.Add(session)
	session.appendOutput([]byte("hello\n"))
	session.finish(7)

	restored := newStoreManager(t, dir)
	got, err := restored.Get(session.ID)
	require.NoError(t, err)
	require.True(t, got.IsDone())
	require.False(t, got.IsInterrupted())
	require.Equal(t, "done", got.GetStatus())
	require.Equal(t, 7, got.GetExitCode())
	require.Contains(t, got.Read(), "hello")
	path, _ := got.SpillInfo()
	require.FileExists(t, path)

	restored.Remove(got.ID)
}

func TestSessionManagerMarksRunningSessionInterruptedOnRestart(t *testing.T) {
	dir := t.TempDir()
	_, session := seedRunningSession(t, dir, "run12345", "partial output")

	restored := newStoreManager(t, dir)
	got, err := restored.Get(session.ID)
	require.NoError(t, err)
	require.True(t, got.IsDone())
	require.True(t, got.IsInterrupted())
	require.Equal(t, "interrupted", got.GetStatus())
	require.Contains(t, got.Read(), "partial output")
	require.Greater(t, got.ExitTime, int64(0))
	require.Nil(t, sessionExitCode(got), "an interrupted session has no known exit code")

	resp := sessionResponse(got.ID, got)
	require.Equal(t, "interrupted", resp.Status)
	require.NotEmpty(t, resp.ArtifactPath)
	require.Nil(t, resp.ExitCode)
	require.Contains(t, resp.Note, "exit status is unknown")

	// The same entry is removed with the 30-minute retention window.
	got.mu.Lock()
	got.ExitTime = time.Now().Add(-31 * time.Minute).Unix()
	got.mu.Unlock()
	restored.persist(got)
	restored.mu.RLock()
	store := restored.store
	restored.mu.RUnlock()
	restored.cleanupOldSessions()
	require.NoFileExists(t, store.recordPath(got.ID))
	require.NoFileExists(t, store.logPath(got.ID))
}

func TestInterruptedSessionActionsAreRefused(t *testing.T) {
	dir := t.TempDir()
	_, session := seedRunningSession(t, dir, "interrupted1", "before restart")

	restarted := newStoreManager(t, dir)
	tool, err := newTestExecTool(t.TempDir(), false)
	require.NoError(t, err)
	tool.sessionManager = restarted
	ctx := toolshared.WithToolContext(context.Background(), "cli", "test")

	for _, args := range []map[string]any{
		{"action": "kill", "sessionId": session.ID},
		{"action": "write", "sessionId": session.ID, "data": "x"},
		{"action": "send-keys", "sessionId": session.ID, "keys": "enter"},
	} {
		result := tool.Execute(ctx, args)
		require.True(t, result.IsError, "%v: %s", args["action"], result.ForLLM)
		require.Contains(t, result.ForLLM, "interrupted by a PicoClaw restart", args["action"])
		require.NotContains(t, result.ForLLM, "exited with code 0", args["action"])
	}

	restarted.Remove(session.ID)
}
