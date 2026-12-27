package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func newDetachTool(t *testing.T) (*ExecTool, context.Context) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell")
	}
	tool, err := newTestExecTool("", false)
	require.NoError(t, err)
	sm := NewSessionManager()
	t.Cleanup(sm.Stop)
	tool.sessionManager = sm
	return tool, toolshared.WithToolContext(context.Background(), "cli", "test")
}

// steerAfter returns a context whose steer signal fires after d.
func steerAfter(ctx context.Context, d time.Duration) context.Context {
	signal := make(chan struct{})
	time.AfterFunc(d, func() { close(signal) })
	return toolshared.WithSteerSignal(ctx, func() <-chan struct{} { return signal })
}

func TestShellTool_ForegroundMovesToSessionOnSteering(t *testing.T) {
	tool, ctx := newDetachTool(t)
	probeDir := t.TempDir()
	t.Setenv("TMPDIR", probeDir)

	done := make(chan *toolshared.ToolResult, 1)
	start := time.Now()
	result := tool.ExecuteAsync(steerAfter(ctx, 200*time.Millisecond), map[string]any{
		"action": "run", "command": "sh -c 'echo before; sleep 1; echo after'",
	}, func(_ context.Context, r *toolshared.ToolResult) { done <- r })
	require.False(t, result.IsError, result.ForLLM)
	require.Less(t, time.Since(start), 900*time.Millisecond, "the call must return before the command ends")

	var moved toolshared.ExecResponse
	require.NoError(t, json.Unmarshal([]byte(result.ForLLM), &moved))
	require.NotEmpty(t, moved.SessionID)
	require.Equal(t, "running", moved.Status)
	require.Contains(t, moved.Note, "moved to a background session")
	require.Contains(t, moved.Note, notifyEnabledNote)

	// The process was not restarted or killed: its whole output arrives once.
	select {
	case notice := <-done:
		require.Contains(t, notice.ForLLM, "before")
		require.Contains(t, notice.ForLLM, "after")
		require.Contains(t, notice.ForLLM, "exitCode: 0")
	case <-time.After(5 * time.Second):
		t.Fatal("completion notification did not arrive")
	}

	read := execResp(t, tool.Execute(ctx, map[string]any{"action": "poll", "sessionId": moved.SessionID}))
	require.Equal(t, "done", read.Status)

	leftovers, err := filepath.Glob(filepath.Join(probeDir, "picoclaw-cwd-*"))
	require.NoError(t, err)
	require.Empty(t, leftovers, "the cwd probe of a moved command must be removed when it exits")
}

func TestShellTool_MovedForegroundNotifyFalseStaysSilent(t *testing.T) {
	tool, ctx := newDetachTool(t)

	done := make(chan *toolshared.ToolResult, 1)
	result := tool.ExecuteAsync(steerAfter(ctx, 100*time.Millisecond), map[string]any{
		"action": "run", "command": "sh -c 'sleep 0.4; echo quiet'", "notify": false,
	}, func(_ context.Context, r *toolshared.ToolResult) { done <- r })
	require.False(t, result.IsError, result.ForLLM)

	var moved toolshared.ExecResponse
	require.NoError(t, json.Unmarshal([]byte(result.ForLLM), &moved))
	require.NotEmpty(t, moved.SessionID)
	require.Contains(t, moved.Note, "No completion notification")

	select {
	case notice := <-done:
		t.Fatalf("notify=false still produced a completion notice: %s", notice.ForLLM)
	case <-time.After(2 * time.Second):
	}
}

func TestShellTool_MovedForegroundPersistsOutput(t *testing.T) {
	tool, ctx := newDetachTool(t)
	storeDir := t.TempDir()
	tool.sessionManager = newStoreManager(t, storeDir)
	ctx = toolshared.WithToolSessionContext(ctx, "main", "session-persist", nil)

	done := make(chan *toolshared.ToolResult, 1)
	result := tool.ExecuteAsync(steerAfter(ctx, 100*time.Millisecond), map[string]any{
		"action": "run", "command": "sh -c 'echo before; sleep 0.3; echo after'",
	}, func(_ context.Context, r *toolshared.ToolResult) { done <- r })
	require.False(t, result.IsError, result.ForLLM)

	var moved toolshared.ExecResponse
	require.NoError(t, json.Unmarshal([]byte(result.ForLLM), &moved))
	require.NotEmpty(t, moved.SessionID)

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("completion notification did not arrive")
	}

	data, err := os.ReadFile(filepath.Join(storeDir, moved.SessionID+".log"))
	require.NoError(t, err, "the moved session must have a durable log")
	require.Contains(t, string(data), "before")
	require.Contains(t, string(data), "after")

	// The completion callback fires when the session is marked done, while the
	// final record is persisted immediately after. Wait for the terminal record
	// so the TempDir cleanup cannot race the writer.
	recordPath := filepath.Join(storeDir, moved.SessionID+".json")
	require.Eventually(t, func() bool {
		raw, err := os.ReadFile(recordPath)
		if err != nil {
			return false
		}
		var rec sessionRecord
		return json.Unmarshal(raw, &rec) == nil && rec.Status == "done"
	}, 5*time.Second, 10*time.Millisecond)
}

func TestShellTool_MovedForegroundCanBeKilled(t *testing.T) {
	tool, ctx := newDetachTool(t)

	result := tool.Execute(steerAfter(ctx, 100*time.Millisecond), map[string]any{
		"action": "run", "command": "sleep 30",
	})
	moved := execResp(t, result)
	require.Equal(t, "running", moved.Status)

	killed := execResp(t, tool.Execute(ctx, map[string]any{"action": "kill", "sessionId": moved.SessionID}))
	require.Equal(t, "done", killed.Status)
}

func TestShellTool_StopKillsOnlyMovedForeground(t *testing.T) {
	tool, ctx := newDetachTool(t)
	ctx = toolshared.WithToolSessionContext(ctx, "main", "session-stop", nil)

	movedResult := tool.ExecuteAsync(steerAfter(ctx, 100*time.Millisecond), map[string]any{
		"action": "run", "command": "sleep 30",
	}, func(_ context.Context, _ *toolshared.ToolResult) {})
	require.False(t, movedResult.IsError, movedResult.ForLLM)
	var moved toolshared.ExecResponse
	require.NoError(t, json.Unmarshal([]byte(movedResult.ForLLM), &moved))
	require.NotEmpty(t, moved.SessionID)

	background := execResp(t, tool.Execute(ctx, map[string]any{
		"action": "run", "command": "sleep 30", "background": true,
	}))
	require.NotEmpty(t, background.SessionID)

	require.Equal(t, 1, tool.KillMovedSessionsForSession("session-stop"))
	require.Equal(t, "done", execResp(t, tool.Execute(ctx, map[string]any{
		"action": "poll", "sessionId": moved.SessionID,
	})).Status)
	require.Equal(t, "running", execResp(t, tool.Execute(ctx, map[string]any{
		"action": "poll", "sessionId": background.SessionID,
	})).Status)

	_ = tool.Execute(ctx, map[string]any{"action": "kill", "sessionId": background.SessionID})
}

func TestShellTool_ForegroundStaysPutWithoutPromotion(t *testing.T) {
	tool, ctx := newDetachTool(t)
	tool.DisableBackgroundPromotion()

	closed := make(chan struct{})
	close(closed)
	ctx = toolshared.WithSteerSignal(ctx, func() <-chan struct{} { return closed })

	result := tool.Execute(ctx, map[string]any{"action": "run", "command": "sh -c 'sleep 0.2; echo inline'"})
	require.False(t, result.IsError, result.ForLLM)
	require.Contains(t, result.ForLLM, execRunMetaPrefix)
	require.Contains(t, result.ForLLM, "inline")

	list := execResp(t, tool.Execute(ctx, map[string]any{"action": "list"}))
	require.Empty(t, list.Sessions)
}

func TestShellTool_ForegroundFinishingFirstIsNotMoved(t *testing.T) {
	tool, ctx := newDetachTool(t)

	result := tool.Execute(steerAfter(ctx, 2*time.Second), map[string]any{"action": "run", "command": "echo quick"})
	require.False(t, result.IsError, result.ForLLM)
	require.Contains(t, result.ForLLM, execRunMetaPrefix)
	require.Contains(t, result.ForLLM, "quick")

	list := execResp(t, tool.Execute(ctx, map[string]any{"action": "list"}))
	require.Empty(t, list.Sessions)
}
